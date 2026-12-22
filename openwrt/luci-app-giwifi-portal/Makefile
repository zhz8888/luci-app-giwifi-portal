include $(TOPDIR)/rules.mk

PKG_NAME:=luci-app-giwifi-portal
PKG_VERSION:=1.0.0_rc1
PKG_RELEASE:=1

PKG_LICENSE:=MIT
PKG_LICENSE_FILES:=LICENSE
PKG_MAINTAINER:=zhz8888 <zhz1021@gmail.com>

LUCI_TITLE:=LuCI Support for GiWiFi Authentication
LUCI_DESCRIPTION:=Web interface for the GiWiFi campus portal auto-login daemon
LUCI_DEPENDS:=+giwifi-portal +luci-base +luci-mod-network
LUCI_PKGARCH:=all
LUCI_MAINTAINER:=zhz8888 <zhz1021@gmail.com>
LUCI_URL:=https://github.com/zhz8888/luci-app-giwifi-portal

# 官方 LuCI feed 的 Makefile 引入点，兼容 OpenWrt 24.10.x（opkg/ipk）与
# 25.12.x（apk）。使用 OpenWrt SDK 单独构建软件包时，必须先把 LuCI feed 安装到 feeds/luci。
include $(TOPDIR)/feeds/luci/luci.mk

# call BuildPackage —— OpenWrt buildroot 要求的目标标记
