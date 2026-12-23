'use strict';

'require view';
'require dom';
'require fs';
'require ui';
'require uci';
'require form';
'require rpc';

/*
 * GiWiFi 认证 — LuCI JavaScript 视图。
 * *
 * * 本视图遵循官方 LuCI JS API 约定：
 * *   - 使用 form.Map，按状态、设置、账号、WiFi 上联与日志分顶层段，对应“网络 → 接口”页签布局；
 * *   - 状态/WiFi/日志段由仅用于界面的 UCI 占位段承载，具有唯一 DOM ID，且不会产生重名页签；
 * *   - DummyValue 显示值通过 cfgvalue() 提供，这是 DummyValue.renderWidget() 实际读取的属性；
 * *     textvalue() 仅供 GridSection 表格预览使用；
 * *   - 所有动态文本都作为数组项传给 E()/dom.content()，使 dom.append() 创建文本节点而非写 HTML；
 * *   - 不覆盖主题，也不直接访问框架内部实现。
 */

const DEVICE_TYPES = [
	[ 'windows', 'Windows' ],
	[ 'ipad', 'iPad' ],
	[ 'iphone', 'iPhone' ],
	[ 'android', 'Android' ]
];

const VERSION = '1.0.0_rc1';

/* 通过 ubus 查询 procd 服务状态，这是权威状态来源。 */
const callServiceList = rpc.declare({
	object: 'service',
	method: 'list',
	expect: { '': {} }
});

/* 读取 netifd 运行时状态，补充 PPPoE/WireGuard 等动态 l3_device。 */
const callNetworkInterfaceDump = rpc.declare({
	object: 'network.interface',
	method: 'dump'
});

// serviceRunning 根据 ubus 的 service.list 结果判断守护进程是否有运行实例。
function serviceRunning(list) {
	const s = list && list['giwifi-portal'];

	if (!s || !s.instances)
		return false;

	return Object.keys(s.instances).some(function(k) {
		return s.instances[k] && s.instances[k].running;
	});
}

/* 列出网络设备名（排除回环接口）。 */
function listIfaces() {
	return fs.list('/sys/class/net').then(function(entries) {
		return (entries || []).map(function(e) {
			return e.name;
		}).filter(function(n) {
			return n != 'lo';
		});
	}).catch(function() {
		return [];
	});
}

/* 执行命令；保留 fs.exec 拒绝原因，业务非零退出码仍由调用方按 stdout/stderr 呈现。 */
function exec(cmd, params) {
	return fs.exec(cmd, params).catch(function(err) {
		return {
			code: -1,
			stdout: '',
			stderr: err && err.message ? String(err.message) : String(err || '')
		};
	});
}

/* RPC/权限失败时显示明确的失败说明，并附带可用的底层错误文本。 */
function execFailureText(res, fallback) {
	const detail = res && res.stderr != null ? String(res.stderr).trim() : '';

	return detail ? fallback + ' (' + detail + ')' : fallback;
}

// sid 返回 UCI 段的内部名称，兼容命名段与匿名段。
function sid(section) {
	return section['.name'] || section.name;
}

// accountSections 读取全部 account 类型的 UCI 段。
function accountSections() {
	return uci.sections('giwifi-portal', 'account') || [];
}

// deviceTypeLabel 把终端类型键映射为界面显示标签。
function deviceTypeLabel(type) {
	for (let i = 0; i < DEVICE_TYPES.length; i++)
		if (DEVICE_TYPES[i][0] == type)
			return DEVICE_TYPES[i][1];

	return type || 'windows';
}

// wifiWanSections 读取全部 wifi_wan 类型配置段；匿名内部 ID 同样由后端校验。
function wifiWanSections() {
	return uci.sections('giwifi-portal', 'wifi_wan') || [];
}

// wifiEncryptionChoices 返回界面支持的无线加密方式；实际校验与写入仍由后端完成。
function wifiEncryptionChoices() {
	return [
		[ 'psk2', _('WPA2-PSK (recommended)') ],
		[ 'sae-mixed', _('WPA2/WPA3 mixed') ],
		[ 'sae', _('WPA3-SAE') ],
		[ 'none', _('Open network (no encryption)') ]
	];
}

// wifiStateLabel 把后端结构化状态键映射为界面文案，不解析后端自由文本。
function wifiStateLabel(state) {
	switch (state) {
	case 'ready':
		return _('Ready');
	case 'down':
		return _('Disconnected');
	case 'no_ipv4':
		return _('No IPv4 address');
	case 'no_gateway':
		return _('No default gateway');
	case 'disabled':
		return _('Disabled');
	default:
		return state || '-';
	}
}

/* UCI 布尔值可能是 1/0、true/false、yes/no 或 on/off。 */
function isTruthy(value, fallback) {
	if (value == null || value === '')
		return !!fallback;

	return /^(1|true|yes|on)$/i.test(String(value));
}

/*
 * LuCI 的弹窗标题经 dom.append 以 HTML 写入，动态账号名必须先做文本转义；
 * 普通弹窗与 stackedMap 的模板字符串标题都依赖这里的转义结果。
 */
function escapeHtmlText(value) {
	return String(value).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
		.replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

/* 账号接口盒中使用的 GiWiFi 图标。 */
function ifaceIcon() {
	return E('img', {
		'src': L.resource('icons/giwifi.svg'),
		'width': '16',
		'height': '16',
		'alt': '',
		'title': 'GiWiFi'
	});
}

return view.extend({
	load: function() {
		return Promise.all([
			/* 旧版配置升级后可能缺少界面的 wifi 占位段；仅在本地 UCI 变更集补建，保存时随表单提交。 */
			uci.load('giwifi-portal').then(function() {
				if (!uci.get('giwifi-portal', 'wifi'))
					uci.add('giwifi-portal', 'wifi', 'wifi');
			}),
			/* network 配置只用于填充接口列表；配置缺失或读取被拒时不得影响页面显示。 */
			L.resolveDefault(uci.load('network'), {}),
			Promise.resolve(VERSION),
			listIfaces(),
			exec('/usr/bin/giwifi-portal', [ 'log' ]),
			L.resolveDefault(callServiceList(), {}),
			/* firewall 配置用于把接口选项限制到 WAN 区域；配置缺失时不得影响页面显示。 */
			L.resolveDefault(uci.load('firewall'), {}),
			L.resolveDefault(callNetworkInterfaceDump(), {})
		]);
	},

	/* 解析防火墙区域关联的网络名。 */
	zoneNetworks: function(zone) {
		const nets = uci.get('firewall', sid(zone), 'network');

		if (Array.isArray(nets))
			return nets;

		return (nets || '').split(/\s+/).filter(Boolean);
	},

	/*
 * 收集属于 WAN 防火墙区域的接口名。
 * *
 * * WAN 区域名不保证叫 "wan"（常见例子是 "wwan"），因此按地址伪装、
 * * 类似 wan 的区域名，或是否属于 "wan"/"wan6" 网络来筛选区域。
 */
	collectWanDevs: function(netifdDump) {
		const devs = [];
		const self = this;
		const runtimeIfaces = netifdDump && Array.isArray(netifdDump.interface) ? netifdDump.interface : [];

		// push 递归展开设备名数组或空白分隔字符串，并按规则去重加入列表。
		function push(d) {
			if (Array.isArray(d)) {
				d.forEach(push);
				return;
			}

			(d || '').split(/\s+/).forEach(function(n) {
				if (n && /^[A-Za-z0-9_.:@-]+$/.test(n) &&
				    n.charAt(0) != '@' && n != 'br-lan' && n != 'lo' &&
				    devs.indexOf(n) == -1)
					devs.push(n);
			});
		}

		// addZone 把防火墙区域关联的网络设备加入 WAN 候选列表。
		function addZone(zone) {
			let zoneHasL3 = false;
			self.zoneNetworks(zone).forEach(function(net) {
				if (!net || net.charAt(0) == '@')
					return;

				const runtime = runtimeIfaces.filter(function(it) {
					return it && it.interface == net;
				});
				const l3Devs = runtime.map(function(it) {
					return it.l3_device;
				}).filter(Boolean);

				if (l3Devs.length) {
					// PPPoE/WireGuard 等动态接口只暴露承载 IPv4 与默认路由的 L3 设备，
					// 不把没有地址的下层物理设备混入可选列表。
					l3Devs.forEach(push);
					zoneHasL3 = true;
					return;
				}

				runtime.forEach(function(it) {
					if (it && it.interface == net) {
						push(it.device);
					}
				});
				push(uci.get('network', net, 'device'));
				push(uci.get('network', net, 'ifname'));
			});

			if (!zoneHasL3)
				push(uci.get('firewall', sid(zone), 'device'));
		}

		const zones = uci.sections('firewall', 'zone') || [];

		// zoneName 返回防火墙区域的名称（小写）。
		function zoneName(zone) {
			return (uci.get('firewall', sid(zone), 'name') || '').toLowerCase();
		}

		// zoneHasWanNet 判断区域是否包含 wan/wan6 网络。
		function zoneHasWanNet(zone) {
			const nets = self.zoneNetworks(zone);

			return nets.indexOf('wan') != -1 || nets.indexOf('wan6') != -1;
		}

		// zoneIsCandidate 排除 LAN 区域，筛选可能的 WAN 区域。
		function zoneIsCandidate(zone) {
			return !/^lan([_-]|$)/.test(zoneName(zone));
		}

		/*
 * 优先选择包含 wan/wan6 网络的区域，其次选择名称类似 wan 的区域，
 * * 最后才回退到地址伪装判定。这样在存在真实 WAN 时不会把地址伪装的访客区带入。
 */
		let wanZones = zones.filter(function(zone) {
			return zoneIsCandidate(zone) && zoneHasWanNet(zone);
		});

		if (!wanZones.length)
			wanZones = zones.filter(function(zone) {
				return zoneIsCandidate(zone) &&
				       /(^|[_-])(wan|wwan|internet|uplink)([_-]|$)/.test(zoneName(zone));
			});

		if (!wanZones.length)
			wanZones = zones.filter(function(zone) {
				return zoneIsCandidate(zone) &&
				       isTruthy(uci.get('firewall', sid(zone), 'masq'), false);
			});

		if (wanZones.length) {
			wanZones.forEach(addZone);

			if (devs.length)
				return devs;
		}

		/* 没有可用的防火墙配置：沿用旧的启发式规则。 */
		return this.collectNetworkWanDevs(netifdDump);
	},

	/* 回退方案：从网络配置收集所有非 LAN 接口。 */
	collectNetworkWanDevs: function(netifdDump) {
		const devs = [];
		const runtimeIfaces = netifdDump && Array.isArray(netifdDump.interface) ? netifdDump.interface : [];

		// push 递归展开设备名并过滤回环、网桥与重复项。
		function push(d) {
			if (Array.isArray(d)) {
				d.forEach(push);
				return;
			}

			(d || '').split(/\s+/).forEach(function(n) {
				if (n && /^[A-Za-z0-9_.:@-]+$/.test(n) &&
				    n != 'br-lan' && n != 'lo' && devs.indexOf(n) == -1)
					devs.push(n);
			});
		}

		(uci.sections('network', 'interface') || []).forEach(function(s) {
			const name = sid(s);

			if (/^lan$/i.test(name))
				return;

			const runtime = runtimeIfaces.filter(function(it) {
				return it && it.interface == name;
			});
			const l3Devs = runtime.map(function(it) {
				return it.l3_device;
			}).filter(Boolean);

			if (l3Devs.length) {
				l3Devs.forEach(push);
				return;
			}

			runtime.forEach(function(it) {
				push(it.device);
			});
			push(uci.get('network', name, 'device'));
			push(uci.get('network', name, 'ifname'));
		});

		return devs;
	},

	/*
	 * WiFi 上联管理面板：通过后端 giwifi-portal wifi 命令完成扫描、状态查询、连接与清理；
	 * UCI 配置的增删改仍走 LuCI 标准 uci 变更与 ui.changes.apply 流程，密码不进入命令行参数。
	 * 所有动态文本只作为 E()/dom.content() 的文本节点写入。
	 */
	wifiPanel: function() {
		const self = this;
		const readonly = !!self.wifiReadonly;
		let report = null;

		const statusBox = E('div', {}, [ E('pre', {}, [ _('Detecting…') ]) ]);
		const uplinksBox = E('div', {}, []);

		function notifyError(msg) {
			ui.addNotification(null, E('p', {}, [ msg ]), 'error');
		}

function renderStatus() {
			dom.content(statusBox, []);
			const nodes = [];
			const warnings = report && Array.isArray(report.warnings) ? report.warnings : [];
			warnings.forEach(function(w) {
				nodes.push(E('pre', {}, [ String(w) ]));
			});
			const uplinks = report && Array.isArray(report.uplinks) ? report.uplinks : [];
			if (!uplinks.length) {
				nodes.push(E('p', {}, [ _('No WiFi uplinks configured') ]));
				dom.content(uplinksBox, nodes);
				return;
			}
			uplinks.forEach(function(u) {
				const name = u.name || '-';
				const onlineText = (u.account_online === true) ? _('Online')
					: (u.account_online === false ? _('Offline') : _('Unknown'));
				const signalText = (typeof u.signal === 'number' && u.signal !== 0)
					? String(u.signal) + ' dBm' : '-';
				const fields = [
					[ _('SSID'), u.ssid || '-' ],
					[ _('Radio'), u.radio || '-' ],
					[ _('Network interface'), u.network || '-' ],
					[ _('State'), wifiStateLabel(u.state) ],
					[ _('Associated'), u.associated ? _('Yes') : _('No') ],
					[ _('Signal'), signalText ],
					[ _('L3 device'), u.l3_device || '-' ],
					[ 'IPv4', u.ipv4 || '-' ],
					[ _('Gateway'), u.gateway || '-' ],
					[ _('Bound account'), u.account || '-' ],
					[ _('Account online status'), onlineText ]
				];
				if (u.reason)
					fields.push([ _('Reason'), String(u.reason) ]);
				const listItems = [];
				fields.forEach(function(item) {
					listItems.push(item[0]);
					listItems.push(item[1]);
				});
				const actions = E('div', { 'class': 'button-row' }, [
					E('button', {
						'class': 'btn cbi-button cbi-button-action',
						'click': ui.createHandlerFn(self, 'handleWifiConnect', name),
						'disabled': readonly || null
					}, [ _('Connect and log in') ]),
					E('button', {
						'class': 'btn cbi-button cbi-button-neutral',
						'click': ui.createHandlerFn(self, 'handleWifiDisconnect', name),
						'disabled': readonly || null
					}, [ _('Disconnect') ]),
					E('button', {
						'class': 'btn cbi-button cbi-button-edit',
						'click': function(ev) {
							if (ev)
								ev.preventDefault();
							openWifiForm(u, false);
						},
						'disabled': readonly || null
					}, [ _('Edit') ]),
					E('button', {
						'class': 'btn cbi-button cbi-button-remove',
						'click': ui.createHandlerFn(self, 'handleWifiDelete', name),
						'disabled': readonly || null
					}, [ _('Delete configuration') ])
				]);
				nodes.push(E('div', { 'class': 'ifacebox' }, [
					E('div', { 'class': 'ifacebox-head' + (u.state === 'ready' ? ' active' : '') },
						E('strong', {}, [ name ])),
					E('div', { 'class': 'ifacebox-body' }, [
						L.itemlist(E('div'), listItems),
						actions
					])
				]));
			});
			dom.content(uplinksBox, nodes);
		}

		function refreshStatus() {
			dom.content(statusBox, [ E('pre', {}, [ _('Detecting…') ]) ]);
			dom.content(uplinksBox, []);
			return exec('/usr/bin/giwifi-portal', [ 'wifi', 'status' ]).then(function(res) {
				const raw = (res.stdout || '').trim();
				if (res.code === -1) {
					report = null;
					dom.content(statusBox, [ E('pre', {}, [ execFailureText(res, _('Failed to retrieve WiFi status. Check the network and try again.')) ]) ]);
					return;
				}
				if (res.code !== 0) {
					report = null;
					dom.content(statusBox, [ E('pre', {}, [ raw || execFailureText(res, _('Failed to execute command. Check permissions and try again.')) ]) ]);
					return;
				}
				let data = null;
				try {
					data = JSON.parse(raw);
				} catch (e) {
					data = null;
				}
				if (!data || !Array.isArray(data.uplinks)) {
					report = null;
					dom.content(statusBox, [ E('pre', {}, [ _('Invalid WiFi status output') ]) ]);
					return;
				}
				report = data;
				renderStatus();
			});
		}

		function firstRadio() {
			const radios = report && Array.isArray(report.radios) ? report.radios : [];
			return radios.length ? (radios[0].radio || '') : '';
		}

		function fieldRow(title, input, description) {
			const content = [ input ];
			if (description)
				content.push(E('div', {}, [ description ]));
			return E('div', { 'class': 'cbi-value' }, [
				E('label', { 'class': 'cbi-value-title' }, [ title ]),
				E('div', { 'class': 'cbi-value-field' }, content)
			]);
		}

		function openWifiForm(initial, isNew) {
			const data = initial || {};
			const nameInput = E('input', {
				'type': 'text', 'class': 'cbi-input-text', 'value': data.name || '',
				'disabled': (!isNew || readonly) ? 'disabled' : null
			});
			const enabledInput = E('input', {
				'type': 'checkbox', 'checked': (data.enabled !== false) ? 'checked' : null,
				'disabled': readonly ? 'disabled' : null
			});
			const radioInput = E('input', {
				'type': 'text', 'class': 'cbi-input-text', 'value': data.radio || firstRadio(),
				'disabled': readonly ? 'disabled' : null
			});
			const ssidInput = E('input', {
				'type': 'text', 'class': 'cbi-input-text', 'value': data.ssid || '',
				'disabled': readonly ? 'disabled' : null
			});
			const bssidInput = E('input', {
				'type': 'text', 'class': 'cbi-input-text', 'value': data.bssid || '',
				'disabled': readonly ? 'disabled' : null
			});
			const encryptionSelect = E('select', { 'class': 'cbi-input-select', 'disabled': readonly ? 'disabled' : null }, []);
			const wantedEnc = data.encryption || 'psk2';
			wifiEncryptionChoices().forEach(function(item) {
				encryptionSelect.appendChild(E('option', {
					'value': item[0],
					'selected': item[0] === wantedEnc ? 'selected' : null
				}, [ item[1] ]));
			});
			const keyInput = E('input', {
				'type': 'password', 'class': 'cbi-input-password', 'value': '',
				'autocomplete': 'new-password',
				'disabled': readonly ? 'disabled' : null
			});
			const networkInput = E('input', {
				'type': 'text', 'class': 'cbi-input-text', 'value': data.network || '',
				'disabled': readonly ? 'disabled' : null
			});
			const keyHint = (wantedEnc === 'none') ? _('The key must be empty for an open network.')
				: (isNew ? _('Enter the WiFi passphrase.') : _('Leave empty to keep the current key.'));

			function valueOf(el) {
				return String(el.value == null ? '' : el.value);
			}

			function save(ev) {
				if (ev)
					ev.preventDefault();
				const sectionName = isNew ? valueOf(nameInput).trim() : (data.name || '');
				if (!/^[A-Za-z0-9_]{1,64}$/.test(sectionName)) {
					notifyError(_('Invalid WiFi uplink name. Use letters, digits and underscores (at most 64 characters).'));
					return;
				}
				if (isNew) {
					const dup = wifiWanSections().some(function(s) {
						return sid(s) == sectionName;
					});
					if (dup) {
						notifyError(_('A WiFi uplink with this name already exists.'));
						return;
					}
				}
				const radio = valueOf(radioInput).trim();
				if (!/^[A-Za-z0-9_]+$/.test(radio)) {
					notifyError(_('Invalid radio name.'));
					return;
				}
				const ssid = valueOf(ssidInput);
				if (!ssid || ssid.length > 32) {
					notifyError(_('SSID is required and must be at most 32 characters.'));
					return;
				}
				const encryption = valueOf(encryptionSelect);
				const key = valueOf(keyInput);
				if (encryption === 'none') {
					if (key) {
						notifyError(_('The key must be empty for an open network.'));
						return;
					}
				} else if (key) {
					if (key.length < 8 || key.length > 63) {
						notifyError(_('WPA passphrase must be 8 to 63 characters.'));
						return;
					}
				} else if (isNew || wantedEnc === 'none' || !uci.get('giwifi-portal', data.name, 'key')) {
					notifyError(_('A passphrase is required for encrypted networks.'));
					return;
				}
				const bssid = valueOf(bssidInput).trim().toLowerCase();
				if (bssid && !/^([0-9a-f]{2}:){5}[0-9a-f]{2}$/.test(bssid)) {
					notifyError(_('Invalid BSSID. Expected format aa:bb:cc:dd:ee:ff.'));
					return;
				}
				const network = valueOf(networkInput).trim();
				if (network && (network.length > 64 || !/^giwifi_wwan[A-Za-z0-9_]*$/.test(network))) {
					notifyError(_('Network name must match giwifi_wwan[A-Za-z0-9_]* and be at most 64 characters.'));
					return;
				}
				const enabled = enabledInput.checked ? '1' : '0';
				const sectionId = isNew ? uci.add('giwifi-portal', 'wifi_wan', sectionName) : data.name;
				uci.set('giwifi-portal', sectionId, 'enabled', enabled);
				uci.set('giwifi-portal', sectionId, 'radio', radio);
				uci.set('giwifi-portal', sectionId, 'ssid', ssid);
				uci.set('giwifi-portal', sectionId, 'encryption', encryption);
				if (key)
					uci.set('giwifi-portal', sectionId, 'key', key);
				if (isNew) {
					if (bssid)
						uci.set('giwifi-portal', sectionId, 'bssid', bssid);
					if (network)
						uci.set('giwifi-portal', sectionId, 'network', network);
				} else {
					if (encryption === 'none')
						uci.set('giwifi-portal', sectionId, 'key', null);
					uci.set('giwifi-portal', sectionId, 'bssid', bssid || null);
					uci.set('giwifi-portal', sectionId, 'network', network || null);
				}
				ui.hideModal();
				return uci.save().then(function() {
					return ui.changes.apply(true);
				}).catch(function(e) {
					notifyError(_('Failed to save: %s').format(e && e.message ? e.message : e));
				});
			}

			ui.showModal(E('span', {}, [ isNew ? _('Add WiFi uplink') : _('Edit WiFi uplink') ]), [
				E('div', {}, [
					fieldRow(_('Section name'), nameInput, _('Letters, digits and underscores only; used as the wifi_wan section name.')),
					fieldRow(_('Enable this WiFi uplink'), enabledInput),
					fieldRow(_('Radio'), radioInput, _('Radio name from the scan results, for example radio0.')),
					fieldRow(_('SSID'), ssidInput),
					fieldRow(_('BSSID (optional)'), bssidInput),
					fieldRow(_('Encryption'), encryptionSelect),
					fieldRow(_('WiFi passphrase'), keyInput, keyHint),
					fieldRow(_('Network interface (optional)'), networkInput, _('Must start with giwifi_wwan; leave empty to derive it from the section name.'))
				]),
				E('div', { 'class': 'button-row' }, [
					E('button', {
						'class': 'btn cbi-button cbi-button-apply',
						'click': save,
						'disabled': readonly || null
					}, [ _('Save WiFi uplink') ]),
					E('button', { 'class': 'btn cbi-button', 'click': ui.hideModal }, [ _('Close') ])
				])
			], 'cbi-modal');
		}

		function scan(ev) {
			if (ev)
				ev.preventDefault();
			const body = E('div', {}, [ E('pre', {}, [ _('Scanning…') ]) ]);
			ui.showModal(E('span', {}, [ _('WiFi scan results') ]), [
				body,
				E('div', { 'class': 'button-row' }, [
					E('button', { 'class': 'btn cbi-button', 'click': ui.hideModal }, [ _('Close') ])
				])
			], 'cbi-modal');
			return exec('/usr/bin/giwifi-portal', [ 'wifi', 'scan' ]).then(function(res) {
				const raw = (res.stdout || '').trim();
				if (res.code === -1) {
					dom.content(body, [ E('pre', {}, [ execFailureText(res, _('Failed to scan WiFi networks. Check the network and try again.')) ]) ]);
					return;
				}
				if (res.code !== 0) {
					dom.content(body, [ E('pre', {}, [ raw || execFailureText(res, _('Failed to execute command. Check permissions and try again.')) ]) ]);
					return;
				}
				let results = null;
				try {
					results = JSON.parse(raw);
				} catch (e) {
					results = null;
				}
				if (!Array.isArray(results)) {
					dom.content(body, [ E('pre', {}, [ _('Invalid WiFi scan output') ]) ]);
					return;
				}
				if (!results.length) {
					dom.content(body, [ E('p', {}, [ _('No WiFi networks found') ]) ]);
					return;
				}
				const rows = results.map(function(r) {
					const ssidText = r.hidden || !r.ssid ? _('(hidden network)') : String(r.ssid);
					const signalText = (typeof r.signal === 'number' && r.signal !== 0) ? String(r.signal) + ' dBm' : '-';
					const encText = r.encryption ? String(r.encryption)
						: (r.encryption_enabled ? _('Encrypted') : _('Open network (no encryption)'));
					let chooseEnc = 'none';
					if (r.encryption_enabled)
						chooseEnc = /sae/i.test(String(r.encryption || '')) ? 'sae-mixed' : 'psk2';
					return E('tr', {}, [
						E('td', {}, [ r.radio || '-' ]),
						E('td', {}, [ ssidText ]),
						E('td', {}, [ r.bssid || '-' ]),
						E('td', {}, [ r.channel != null ? String(r.channel) : '-' ]),
						E('td', {}, [ signalText ]),
						E('td', {}, [ encText ]),
						E('td', {}, [
							E('button', {
								'class': 'btn cbi-button cbi-button-action',
								'click': function(ev2) {
									if (ev2)
										ev2.preventDefault();
									ui.hideModal();
									openWifiForm({
										name: '',
										enabled: true,
										radio: r.radio || firstRadio(),
										ssid: r.ssid || '',
										bssid: r.bssid || '',
										encryption: chooseEnc,
										network: ''
									}, true);
								},
								'disabled': readonly || null
							}, [ _('Use this network') ])
						])
					]);
				});
				const table = E('table', {}, [
					E('thead', {}, [ E('tr', {}, [
						E('th', {}, [ _('Radio') ]),
						E('th', {}, [ _('SSID') ]),
						E('th', {}, [ _('BSSID') ]),
						E('th', {}, [ _('Channel') ]),
						E('th', {}, [ _('Signal') ]),
						E('th', {}, [ _('Encryption') ]),
						E('th', {}, [ _('Action') ])
					]) ]),
					E('tbody', {}, rows)
				]);
				dom.content(body, [ table ]);
			});
		}

		refreshStatus();

		const toolbar = E('div', { 'class': 'button-row' }, [
			E('button', {
				'class': 'btn cbi-button cbi-button-action',
				'click': function(ev) {
					if (ev)
						ev.preventDefault();
					refreshStatus();
				}
			}, [ _('Refresh WiFi status') ]),
			E('button', {
				'class': 'btn cbi-button cbi-button-action',
				'click': function(ev) {
					if (ev)
						ev.preventDefault();
					openWifiForm(null, true);
				},
				'disabled': readonly || null
			}, [ _('Add WiFi uplink') ]),
			E('button', {
				'class': 'btn cbi-button cbi-button-neutral',
				'click': scan,
				'disabled': readonly || null
			}, [ _('Scan WiFi') ])
		]);

		return E('div', {}, [
			toolbar,
			E('p', {}, [ _('WiFi uplinks are managed by /usr/bin/giwifi-portal wifi, which only edits plugin-prefixed wireless and network sections. Save changes first, then use Connect and log in to apply and verify the uplink.') ]),
			statusBox,
			uplinksBox
		]);
	},

	/*
 * 先渲染占位提示，再异步查询守护进程。
 * * status 命令会探测每个已配置接口，在断链时可能阻塞数秒，
 * * 因此若在 load() 中执行会拖慢整页加载。
 */
	statusValue: function() {
		const body = E('pre', {}, [ _('Detecting…') ]);
		const self = this;

		// refresh 重新查询并渲染守护进程状态，供定时刷新与手动刷新复用。
		function refresh(ev) {
			if (ev)
				ev.preventDefault();

			dom.content(body, [ _('Detecting…') ]);

			return exec('/usr/bin/giwifi-portal', [ 'status' ]).then(function(res) {
				const stdout = (res.stdout || '').trim();
				let text;

				if (res.code === -1)
					text = execFailureText(res, _('Failed to retrieve status. Check the network and try again.'));
				else if (stdout)
					text = stdout;
				else if (res.code !== 0)
					text = execFailureText(res, _('Failed to execute command. Check permissions and try again.'));
				else
					text = _('No enabled accounts');

				dom.content(body, [ text ]);
			});
		}

		refresh();

		return E('div', {}, [
			body,
			E('button', {
				'class': 'btn cbi-button cbi-button-action',
				'click': ui.createHandlerFn(self, refresh)
			}, [ _('Refresh') ])
		]);
	},

	render: function(data) {
		const version = data[2],
		      netdevs = data[3],
		      logRes = data[4] || {},
		      svcList = data[5] || {},
		      netifdDump = data[7] || {};
		const logOut = (logRes.stdout || '').trim();
		const logFailure = logRes.code === -1 || (logRes.code !== 0 && !logOut);

		const running = serviceRunning(svcList),
		      mainEnabled = isTruthy(uci.get('giwifi-portal', 'main', 'enabled'), false),
		      logText = logFailure
				? execFailureText(logRes, _('Failed to execute command. Check permissions and try again.'))
				: (logOut || _('No authentication log entries'));

		const self = this;

		const m = new form.Map('giwifi-portal', _('GiWiFi Authentication'),
			_('Automatically log in to the GiWiFi campus portal. Supports multiple accounts and interfaces, and re-authenticates when the session drops.'));

		m.tabbed = true;

		/*
 * 五个顶层页签，与“网络 → 接口”布局一致。
 * * 状态/WiFi/日志的 UCI 段仅为界面占位，不携带选项，守护进程会忽略它们。
 */
		const s1 = m.section(form.NamedSection, 'status', 'status', _('Status'));
		const s2 = m.section(form.NamedSection, 'main', 'giwifi', _('Settings'));
		const s3 = m.section(form.GridSection, 'account', _('Accounts'));
		const s4 = m.section(form.NamedSection, 'wifi', 'wifi', _('WiFi Uplink'));
		const s5 = m.section(form.NamedSection, 'log', 'log', _('Log'));

		let o = s1.option(form.DummyValue, '_version', _('Version'));
		o.cfgvalue = function() {
			return version;
		};

		o = s1.option(form.DummyValue, '_daemon', _('Daemon'));
		o.cfgvalue = function() {
			return running ? _('Running') : _('Stopped');
		};

		o = s1.option(form.DummyValue, '_switch', _('Global Switch'));
		o.cfgvalue = function() {
			return mainEnabled ? _('Enabled') : _('Disabled');
		};

		o = s1.option(form.DummyValue, '_status', _('Account Status'));
		o.cfgvalue = function() {
			return self.statusValue();
		};

		o = s4.option(form.DummyValue, '_wifi');
		o.cfgvalue = function() {
			return self.wifiPanel();
		};

		o = s5.option(form.DummyValue, '_log', _('Recent Authentication Log'));
		o.cfgvalue = function() {
			return E('pre', {}, [ logText ]);
		};

		o = s2.option(form.Flag, 'enabled', _('Enable daemon'));
		o.default = '0';

		o = s2.option(form.Value, 'base_url', _('Portal base URL'));
		o.default = 'http://10.189.1.3';
		o.rmempty = false;
		o.validate = function(section_id, value) {
			if (!/^https?:\/\/\S+$/.test(value))
				return _('Invalid URL');

			return true;
		};

		o = s2.option(form.Value, 'interval', _('Poll interval (seconds)'));
		o.default = '30';
		o.datatype = 'range(10,3600)';
		o.rmempty = false;

		o = s2.option(form.Flag, 'ecmp_enabled', _('Automatic ECMP load balancing'));
		o.default = '1';
		o.description = _('Build a native ECMP default route from the interfaces bound by enabled accounts. Stop mwan3 before using this mode.');

		o = s2.option(form.Flag, 'iface_restart_enabled', _('Restart interface on schedule'));
		o.default = '0';

		o = s2.option(form.ListValue, 'iface_restart_time', _('Restart time'));
		o.default = '04:00';
		o.rmempty = false;
		o.description = _('Local time on the router');
		for (let hour = 0; hour < 24; hour++) {
			for (let minute = 0; minute < 60; minute += 15) {
				const value = ('0' + hour).slice(-2) + ':' + ('0' + minute).slice(-2);
				o.value(value, value);
			}
		}

		o = s2.option(form.Flag, 'relogin_enabled', _('Scheduled re-login'));
		o.default = '0';
		o.description = _('Force every enabled account to log out and authenticate again at the configured time each day.');

		o = s2.option(form.ListValue, 'relogin_time', _('Re-login time'));
		o.default = '04:30';
		o.rmempty = false;
		o.description = _('Local time on the router');
		for (let hour = 0; hour < 24; hour++) {
			for (let minute = 0; minute < 60; minute += 15) {
				const value = ('0' + hour).slice(-2) + ':' + ('0' + minute).slice(-2);
				o.value(value, value);
			}
		}

		o = s2.option(form.Value, 'relogin_jitter', _('Re-login account interval (seconds)'));
		o.default = '8';
		o.datatype = 'range(0,300)';
		o.rmempty = false;
		o.description = _('Random delay between accounts during scheduled re-login to reduce Portal rate limiting.');

		o = s2.option(form.ListValue, 'ua3f_sync_ua', _('UA3F terminal type synchronization'));
		o.value('', _('Do not synchronize (leave UA3F unchanged)'));
		DEVICE_TYPES.forEach(function(t) {
			o.value(t[0], t[1]);
		});
		o.default = '';

		/*
 * 账号列表：左侧为紧凑接口盒，中间为详情，右侧为操作按钮，
 * * 与“网络 → 接口”行布局一致。
 */

		s3.anonymous = true;
		s3.addremove = true;
		s3.addbtntitle = _('Add Account');
		s3.modaltitle = function(section_id) {
			const user = uci.get('giwifi-portal', section_id, 'username');

			return user ? _('Edit Account') + ' - ' + escapeHtmlText(user) : _('Add Account');
		};

		o = s3.option(form.DummyValue, '_ifacebox');
		o.modalonly = false;
		o.textvalue = function(section_id) {
			const wifiWan = uci.get('giwifi-portal', section_id, 'wifi_wan');
			const iface = wifiWan ? 'wifi:' + wifiWan : (uci.get('giwifi-portal', section_id, 'interface') || '-');
			const user = uci.get('giwifi-portal', section_id, 'username') || '-';
			const enabled = isTruthy(uci.get('giwifi-portal', section_id, 'enabled'), true);

			return E('div', { 'class': 'ifacebox' }, [
				E('div', { 'class': 'ifacebox-head' + (enabled ? ' active' : '') },
					E('strong', {}, [ iface ])),
				E('div', { 'class': 'ifacebox-body' }, [
					ifaceIcon(),
					E('br'),
					E('small', {}, [ user ])
				])
			]);
		};

		o = s3.option(form.DummyValue, '_ifacestat');
		o.modalonly = false;
		o.textvalue = function(section_id) {
			const enabled = uci.get('giwifi-portal', section_id, 'enabled');
			const rebind = uci.get('giwifi-portal', section_id, 'auto_rebind');

			const items = [
				_('Device type'), deviceTypeLabel(uci.get('giwifi-portal', section_id, 'device_type')),
				_('Account status'), isTruthy(enabled, true) ? _('Enabled') : _('Disabled'),
				_('Auto rebind'), isTruthy(rebind, false) ? _('Enabled') : _('Disabled')
			];
			const wifiWan = uci.get('giwifi-portal', section_id, 'wifi_wan');
			if (wifiWan) {
				items.push(_('WiFi uplink'));
				items.push(wifiWan);
			}
			return L.itemlist(E('div'), items);
		};

		let wanDevs = this.collectWanDevs(netifdDump);

		if (!wanDevs.length)
			wanDevs = netdevs.filter(function(n) {
				return /^[A-Za-z0-9_.:@-]+$/.test(n) &&
				       n != 'br-lan' && n != 'lo';
			});

		const ifaceChoices = wanDevs.slice();
		/* 已保存值即使当前不在候选（隧道未建立、配置读取失败）也必须保留，避免编辑其它字段时被首项替换。 */
		accountSections().forEach(function(s) {
			const cur = uci.get('giwifi-portal', sid(s), 'interface');
			if (typeof cur === 'string' && cur && ifaceChoices.indexOf(cur) == -1)
				ifaceChoices.push(cur);
		});

		o = s3.option(form.ListValue, 'wifi_wan', _('WiFi uplink'));
		o.modalonly = true;
		o.rmempty = true;
		o.description = _('Bind the account to a plugin-managed WiFi uplink; the authentication interface is resolved dynamically from its current l3_device.');
		o.value('', _('None (bind a static interface)'));

		const wifiWanChoices = [];
		wifiWanSections().forEach(function(s) {
			const name = sid(s);
			if (name && wifiWanChoices.indexOf(name) == -1)
				wifiWanChoices.push(name);
		});
		accountSections().forEach(function(s) {
			const cur = uci.get('giwifi-portal', sid(s), 'wifi_wan');
			if (typeof cur === 'string' && cur && wifiWanChoices.indexOf(cur) == -1)
				wifiWanChoices.push(cur);
		});
		wifiWanChoices.forEach(function(n) {
			o.value(n);
		});
		o.validate = function(section_id, value) {
			if (!value)
				return true;

			if (!/^[A-Za-z0-9_]{1,64}$/.test(value))
				return _('Invalid WiFi uplink name. Use letters, digits and underscores (at most 64 characters).');

			let dup = null;
			accountSections().forEach(function(s) {
				const other = sid(s);
				if (other == section_id)
					return;
				if (uci.get('giwifi-portal', other, 'wifi_wan') == value)
					dup = other;
			});
			if (dup != null)
				return _('WiFi uplink "%s" is already bound to account "%s". Please remove the duplicate binding first.').format(value, dup);

			return true;
		};

		o = s3.option(form.ListValue, 'interface', _('Interface'));
		o.modalonly = true;
		o.rmempty = false;
		ifaceChoices.forEach(function(n) {
			o.value(n);
		});
		o.validate = function(section_id, value) {
			let dup = null;

			if (uci.get('giwifi-portal', section_id, 'wifi_wan'))
				return true;

			accountSections().forEach(function(s) {
				const other = sid(s);

				if (other == section_id)
					return;

				if (uci.get('giwifi-portal', other, 'wifi_wan'))
					return;

				if (uci.get('giwifi-portal', other, 'interface') == value)
					dup = other;
			});

			if (dup != null)
				return _('Interface "%s" is already bound to account "%s". Please remove the duplicate binding first.').format(value, dup);

			return true;
		};

		o = s3.option(form.Value, 'username', _('Username'));
		o.modalonly = true;
		o.rmempty = false;

		o = s3.option(form.Value, 'password', _('Password'));
		o.modalonly = true;
		o.password = true;
		o.rmempty = false;

		o = s3.option(form.ListValue, 'device_type', _('Device type'));
		o.modalonly = true;
		DEVICE_TYPES.forEach(function(t) {
			o.value(t[0], t[1]);
		});
		o.default = 'windows';

		o = s3.option(form.Value, 'device_ua', _('Custom User-Agent (optional)'));
		o.modalonly = true;

		o = s3.option(form.Flag, 'auto_rebind', _('Automatically rebind MAC'));
		o.modalonly = true;

		/*
 * 把行操作按钮加入标准操作容器，使主题的 flex 布局同样作用于它们。
 * * 显式传入标准 "Edit" 标签：即使 super() 直接解析到 TableSection，
 * * 也能保留原生编辑按钮。
 */
		s3.renderRowActions = function(section_id) {
			const tdEl = this.super('renderRowActions', [ section_id, _('Edit') ]);
			const actions = tdEl.lastChild;

			if (!actions)
				return tdEl;

			const cur = uci.get('giwifi-portal', section_id, 'enabled'),
			      enabled = isTruthy(cur, true);

			const loginBtn = E('button', {
				'class': 'btn cbi-button cbi-button-apply',
				'click': ui.createHandlerFn(this, 'handleAccountLogin', section_id),
				'title': _('Log in; if already online, force a re-login'),
				'disabled': this.map.readonly || null
			}, [ _('Log in') ]);

			const toggleBtn = E('button', {
				'class': 'btn cbi-button cbi-button-neutral',
				'click': ui.createHandlerFn(this, 'handleAccountToggle', section_id),
				'disabled': this.map.readonly || null
			}, [ enabled ? _('Stop') : _('Enable') ]);

			/* 保留原生编辑/删除按钮；若 super() 实现遗漏编辑按钮，则补一个回退编辑按钮。 */
			let editBtn = actions.querySelector('button.cbi-button-edit');

			if (!editBtn)
				editBtn = E('button', {
					'title': _('Edit'),
					'class': 'btn cbi-button cbi-button-edit',
					'click': ui.createHandlerFn(this, 'renderMoreOptionsModal', section_id)
				}, [ _('Edit') ]);

			const delBtn = actions.querySelector('button.cbi-button-remove');

			dom.content(actions, [ loginBtn, toggleBtn, editBtn, delBtn ].filter(Boolean));

			return tdEl;
		};

		/*
		 * 登录单个账号时用带字段类型的选择器传参，后端只按对应字段匹配，
		 * 避免接口名/用户名恰好等于另一账号段名时误操作。显示文本仍用
		 * 可读的接口名、用户名或段 ID。
		 */
		s3.handleAccountLogin = function(section_id, ev) {
			let iface = uci.get('giwifi-portal', section_id, 'interface');
			const wifiWan = uci.get('giwifi-portal', section_id, 'wifi_wan'),
			      username = uci.get('giwifi-portal', section_id, 'username'),
			      target = wifiWan ? ('wifi:' + wifiWan) : (iface || username || section_id);
			// 绑定 wifi_wan 的账号不使用静态 interface 选择器，避免设备名变化后误操作其他账号。
			if (wifiWan)
				iface = '';
			const loginTarget = iface ? '@interface:' + iface
			                  : (username ? '@username:' + username : '@section:' + section_id);

			return exec('/usr/bin/giwifi-portal', [ 'login', loginTarget ]).then(function(res) {
				const raw = ((res.stdout || '') + (res.stderr || '')).trim();
				const out = (res.code === -1)
					? execFailureText(res, _('Failed to execute command. Check permissions and try again.'))
					: (raw || _('(no output)'));

				ui.showModal(E('span', {}, [ _('Login result'), ' - ', target ]), [
					E('pre', {}, [ out ]),
					E('div', { 'class': 'button-row' }, [
						E('button', { 'class': 'btn cbi-button', 'click': ui.hideModal }, [ _('Close') ])
					])
				], 'cbi-modal');
			});
		};

		/*
 * 通过框架的直接 UCI 变更流程开关单个账号。这里只改 enabled 标志，
 * * 因此行操作不会隐式保存无关的表单输入。
 */
		s3.handleAccountToggle = function(section_id, ev) {
			const cur = uci.get('giwifi-portal', section_id, 'enabled'),
			      enabled = isTruthy(cur, true);

			uci.set('giwifi-portal', section_id, 'enabled', enabled ? '0' : '1');

			return uci.save().then(function() {
				ui.changes.apply(true);
			}).catch(function(e) {
				ui.addNotification(null, E('p', {}, [
					e && e.message ? e.message : e
				]), 'error');
			});
		};

		self.wifiReadonly = !!m.readonly;

		return m.render();
	},

	/*
	 * 调用后端连接并登录指定 wifi_wan；命令只接收段名，WiFi 密码始终由后端从 UCI 读取。
	 * 输出统一放入文本节点 <pre>，退出码与错误原因显式展示。
	 */
	handleWifiConnect: function(name, ev) {
		if (ev)
			ev.preventDefault();
		return exec('/usr/bin/giwifi-portal', [ 'wifi', 'connect', name ]).then(function(res) {
			const raw = ((res.stdout || '') + (res.stderr || '')).trim();
			const out = (res.code === -1)
				? execFailureText(res, _('Failed to execute command. Check permissions and try again.'))
				: (raw || (res.code === 0 ? _('(no output)') : _('Connect failed')));
			ui.showModal(E('span', {}, [ _('WiFi connection result'), ' - ', name ]), [
				E('pre', {}, [ out ]),
				E('div', { 'class': 'button-row' }, [
					E('button', { 'class': 'btn cbi-button', 'click': ui.hideModal }, [ _('Close') ])
				])
			], 'cbi-modal');
		});
	},

	/* 断开指定 wifi_wan 并清理插件生成的 wireless/network 段，保留 giwifi-portal 中的 wifi_wan 配置。 */
	handleWifiDisconnect: function(name, ev) {
		if (ev)
			ev.preventDefault();
		return exec('/usr/bin/giwifi-portal', [ 'wifi', 'remove', name ]).then(function(res) {
			const raw = ((res.stdout || '') + (res.stderr || '')).trim();
			const out = (res.code === -1)
				? execFailureText(res, _('Failed to execute command. Check permissions and try again.'))
				: (raw || (res.code === 0 ? _('(no output)') : _('Disconnect failed')));
			ui.showModal(E('span', {}, [ _('WiFi disconnect result'), ' - ', name ]), [
				E('pre', {}, [ out ]),
				E('div', { 'class': 'button-row' }, [
					E('button', { 'class': 'btn cbi-button', 'click': ui.hideModal }, [ _('Close') ])
				])
			], 'cbi-modal');
		});
	},

	/* 删除 wifi_wan 配置前先清理其生成的无线/网络段；任一步失败都显式提示并且不提交 UCI。 */
	handleWifiDelete: function(name, ev) {
		if (ev)
			ev.preventDefault();
		if (!window.confirm(_('Delete the WiFi uplink configuration "%s"?').format(name)))
			return Promise.resolve();
		return exec('/usr/bin/giwifi-portal', [ 'wifi', 'remove', name ]).then(function(res) {
			const raw = ((res.stdout || '') + (res.stderr || '')).trim();
			if (res.code !== 0) {
				const out = (res.code === -1)
					? execFailureText(res, _('Failed to execute command. Check permissions and try again.'))
					: (raw || _('Failed to remove managed WiFi configuration'));
				ui.showModal(E('span', {}, [ _('WiFi delete failed') ]), [
					E('pre', {}, [ out ]),
					E('div', { 'class': 'button-row' }, [
						E('button', { 'class': 'btn cbi-button', 'click': ui.hideModal }, [ _('Close') ])
					])
				], 'cbi-modal');
				return;
			}
			uci.remove('giwifi-portal', name);
			return uci.save().then(function() {
				return ui.changes.apply(true);
			}).catch(function(e) {
				ui.addNotification(null, E('p', {}, [
					_('Failed to save: %s').format(e && e.message ? e.message : e)
				]), 'error');
			});
		});
	},

	/* 表单解析完成后拒绝重复的接口绑定；绑定 wifi_wan 的账号忽略静态 interface。 */
	findDuplicateIface: function() {
		const seen = Object.create(null);
		let dup = null;

		accountSections().forEach(function(s) {
			const name = sid(s),
			      iface = uci.get('giwifi-portal', name, 'interface');

			if (uci.get('giwifi-portal', name, 'wifi_wan'))
				return;

			if (!iface)
				return;

			if (seen[iface] != null)
				dup = iface;

			seen[iface] = name;
		});

		return dup;
	},

	/* 检查同一 wifi_wan 是否被多个账号绑定。 */
	findDuplicateWifiWAN: function() {
		const seen = Object.create(null);
		let dup = null;

		accountSections().forEach(function(s) {
			const name = sid(s),
			      wifiWan = uci.get('giwifi-portal', name, 'wifi_wan');

			if (!wifiWan)
				return;

			if (seen[wifiWan] != null)
				dup = wifiWan;

			seen[wifiWan] = name;
		});

		return dup;
	},

	/*
 * 通过框架标准变更流程保存并应用。
 * * 重复接口检查在 Map.save() 的回调中执行，即表单解析之后、
 * * UCI 变更提交给 rpcd 之前，因此非法绑定不会进入待提交变更集。
 */
	handleSaveApply: function(ev, mode) {
		const self = this;
		const mapNode = document.querySelector('#maincontent .cbi-map');
		const mapObj = mapNode ? dom.findClassInstance(mapNode) : null;

		// validateBindings 在保存前检查是否存在重复绑定的接口或 wifi_wan，并抛出界面错误。
		function validateBindings() {
			const dup = self.findDuplicateIface();

			if (dup != null)
				throw new Error(_('Interface "%s" is bound to multiple accounts. Please remove the duplicate binding first.').format(dup));

			const dupWifi = self.findDuplicateWifiWAN();

			if (dupWifi != null)
				throw new Error(_('WiFi uplink "%s" is bound to multiple accounts. Please remove the duplicate binding first.').format(dupWifi));
		}

		const save = mapObj
			? mapObj.save(validateBindings, true)
			: this.handleSave(ev);

		return save.then(function() {
			return ui.changes.apply(mode == '0');
		}).catch(function(e) {
			ui.addNotification(null, E('p', {}, [
				_('Failed to save: %s').format(e && e.message ? e.message : e)
			]), 'error');
		});
	}
});
