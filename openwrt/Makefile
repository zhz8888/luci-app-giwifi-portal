include $(TOPDIR)/rules.mk

PKG_NAME:=giwifi-portal
PKG_VERSION:=1.0.0_rc1
PKG_RELEASE:=1

PKG_MAINTAINER:=zhz8888 <zhz1021@gmail.com>
PKG_LICENSE:=MIT
PKG_LICENSE_FILES:=LICENSE
PKG_URL:=https://github.com/zhz8888/luci-app-giwifi-portal

# 运行时是静态 Go 二进制（CGO_ENABLED=0、GOOS=linux），同时支持 OpenWrt 24.10.x（opkg/ipk）
# 与 25.12.x（apk）。因此本软件包依赖目标架构：每种包格式、每个受支持的目标架构都需单独构建。
# 构建工具链来自 packages feed（lang/golang）；Go 编译器只安装在构建机，绝不安装到路由器。
PKG_BUILD_DEPENDS:=golang/host
PKG_BUILD_PARALLEL:=1
PKG_BUILD_FLAGS:=no-mips16

# UA3F 风格仓库布局：go.mod/go.sum/main.go/cmd/internal 位于仓库根；
# Build/Prepare 从上层包快照把它们复制进 $(PKG_BUILD_DIR)，构建过程不写源码检出树。
GO_PKG:=github.com/zhz8888/luci-app-giwifi-portal
GO_PKG_BUILD_PKG:=github.com/zhz8888/luci-app-giwifi-portal
GO_PKG_LDFLAGS_X:=github.com/zhz8888/luci-app-giwifi-portal/internal/version.Version=$(PKG_VERSION)

include $(INCLUDE_DIR)/package.mk
include $(TOPDIR)/feeds/packages/lang/golang/golang-package.mk

# 24.10 的 golang-package.mk 不通过 GO_PKG_VARS 注入 PATH，host Go 位于 staging_dir/hostpkg/bin；
# 25.12 通过 GO_BIN_PATH 选择默认版本。统一优先使用 GO_PKG_VARS 提供的 go，兼容两代打包脚本。
GO ?= $(if $(strip $(GO_BIN_PATH)),go,$(STAGING_DIR_HOSTPKG)/bin/go)

define Package/giwifi-portal
  SECTION:=net
  CATEGORY:=Network
  TITLE:=GiWiFi campus auto-login (Web authLogin, static Go binary)
  DEPENDS:=+ip-full +ca-bundle
endef

define Package/giwifi-portal/description
  Automatically logs the OpenWrt router into the GiWiFi campus portal
  using the Web authLogin flow (AES-128-CBC + ZeroPadding).
  Checks online state via /gportal/web/queryAuthState and re-logs in
  when the session drops. The daemon is a static Go binary: there is no
  interpreter or shared library runtime dependency, only ip-full (ECMP
  multipath) and ca-bundle (TLS trust store for HTTPS portals).
  The LuCI user interface is provided by the separate luci-app-giwifi-portal
  package.
endef

# 把仓库根 Go 模块复制进 SDK 构建树（UA3F 布局：本 Makefile 位于 openwrt/，
# Go 模块根在 ../）。此处不使用 PKG_SOURCE 源码下载。
define Build/Prepare
	rm -rf $(PKG_BUILD_DIR)
	mkdir -p $(PKG_BUILD_DIR)
	$(CP) ../go.mod ../go.sum ../main.go ../cmd ../internal $(PKG_BUILD_DIR)/
endef

# golang-package.mk 通常会把源码暂存到 .go_work/src 供 GOPATH 风格构建；
# 本包直接在模块目录就地构建，因此不需要这一步暂存复制。
define Build/Configure
endef

# golang-package.mk 会用 Build/InstallDev 把暂存的 GOPATH 源码复制到暂存目录。
# 本包没有需要导出的库源码，因此必须把这步置空；否则构建会因为
# 被覆盖的 Build/Configure 没有创建 .go_work/src 而失败。
define Build/InstallDev
endef

# 针对 SDK 目标架构的静态交叉构建。GOARCH/GOARM/GOMIPS 等取自
# golang-values.mk（$(GO_PKG_VARS)），使其与 OpenWrt 目标一致；
# 关闭 CGO 以生成不依赖 libc/musl 的完全静态 ELF。
define Build/Compile
	mkdir -p $(PKG_INSTALL_DIR)/usr/bin
	( cd $(PKG_BUILD_DIR) && \
	  $(GO_PKG_VARS) \
	  CGO_ENABLED=0 \
	  GOOS=linux \
	  GOTOOLCHAIN=local \
	  GOPROXY=off \
	  GOWORK=off \
	  $(GO) build \
	    -trimpath \
	    -buildvcs=false \
	    -tags 'netgo osusergo' \
	    -ldflags '-s -w -X $(GO_PKG_LDFLAGS_X)' \
	    -o $(PKG_INSTALL_DIR)/usr/bin/giwifi-portal \
	    . )
endef

# 用户配置在 apk/ipk 升级过程中保持不变。
define Package/giwifi-portal/conffiles
/etc/config/giwifi-portal
endef

# 启动策略：全新安装与升级都启用服务包装脚本并调用 init。默认 enabled=0 时
# start_service 只注册 procd 服务与配置变更触发器，不创建守护实例；这样用户
# 首次在 LuCI 打开总开关并“保存并应用”时 reload 触发器已经存在，可以立即启动。
# 升级时调用 restart，让新二进制按原有配置状态生效（有启用账号才运行实例）。
define Package/giwifi-portal/postinst
#!/bin/sh
[ "$${IPKG_NO_SCRIPT:-0}" = "1" ] && exit 0
[ -n "$${IPKG_INSTROOT}" ] && [ "$${IPKG_INSTROOT}" != "/" ] && exit 0
/etc/init.d/giwifi-portal enable 2>/dev/null || true
if [ "$${PKG_UPGRADE:-0}" = "1" ] || [ "$${IPKG_UPGRADE:-0}" = "1" ]; then
    /etc/init.d/giwifi-portal restart 2>/dev/null || true
else
    # 全新安装：start 即使因默认禁用而不建实例，rc_procd 仍会注册 procd 触发器。
    /etc/init.d/giwifi-portal start 2>/dev/null || true
fi
exit 0
endef

# 卸载或升级前先停止并停用服务，避免残留 rc.d 链接。
define Package/giwifi-portal/prerm
#!/bin/sh
[ -n "$${IPKG_INSTROOT}" ] && [ "$${IPKG_INSTROOT}" != "/" ] && exit 0
/etc/init.d/giwifi-portal stop 2>/dev/null || true
/etc/init.d/giwifi-portal disable 2>/dev/null || true
exit 0
endef

# 仅把编译出的 ELF 安装到 /usr/bin。旧式解释型入口曾经位于包 files 树中，
# 现在有意不再打包；下面只安装两代 OpenWrt 均支持的 shell 脚本与支持模板。
define Package/giwifi-portal/install
	$(INSTALL_DIR) $(1)/usr/bin
	$(INSTALL_BIN) $(PKG_INSTALL_DIR)/usr/bin/giwifi-portal $(1)/usr/bin/giwifi-portal
	$(INSTALL_DIR) $(1)/usr/sbin
	$(INSTALL_BIN) ./files/giwifi-policy $(1)/usr/sbin/giwifi-policy
	$(INSTALL_DIR) $(1)/etc/init.d
	$(INSTALL_BIN) ./files/giwifi-portal.init $(1)/etc/init.d/giwifi-portal
	$(INSTALL_DIR) $(1)/etc/hotplug.d/iface
	$(INSTALL_BIN) ./files/90-giwifi-policy $(1)/etc/hotplug.d/iface/90-giwifi-policy
	$(INSTALL_DIR) $(1)/etc/sysctl.d
	$(INSTALL_DATA) ./files/99-giwifi-ecmp.conf $(1)/etc/sysctl.d/99-giwifi-ecmp.conf
	$(INSTALL_DIR) $(1)/etc/config
	$(INSTALL_DATA) ../configs/giwifi-portal $(1)/etc/config/giwifi-portal
endef

$(eval $(call BuildPackage,giwifi-portal))
