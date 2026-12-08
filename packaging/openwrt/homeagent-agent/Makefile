include $(TOPDIR)/rules.mk

PKG_NAME:=homeagent-agent-openwrt
PKG_VERSION:=0.6.35
PKG_RELEASE:=1
PKG_BUILD_FLAGS:=no-mips16

include $(INCLUDE_DIR)/package.mk

HOMEAGENT_SOURCE ?= $(CURDIR)/../../../cmd/homeagent-agent-openwrt
HOMEAGENT_ARCH = $(if $(filter mipsel,$(ARCH)),mipsle,$(if $(filter aarch64,$(ARCH)),arm64,$(if $(filter x86_64,$(ARCH)),amd64,$(ARCH))))

define Package/homeagent-agent-openwrt
  SECTION:=utils
  CATEGORY:=Utilities
  TITLE:=HomeAgent client for OpenWrt
  DEPENDS:=+libcurl +libjson-c +ca-bundle +dropbear +ubus
endef

define Build/Prepare
	mkdir -p $(PKG_BUILD_DIR)
	$(CP) $(HOMEAGENT_SOURCE)/Makefile $(HOMEAGENT_SOURCE)/*.[ch] $(PKG_BUILD_DIR)/
endef

define Build/Compile
	$(MAKE) -C $(PKG_BUILD_DIR) \
		CC="$(TARGET_CC)" ARCH="$(HOMEAGENT_ARCH)" VERSION="v$(PKG_VERSION)" \
		CFLAGS="$(TARGET_CFLAGS) -std=c11 -Os -Wall -Wextra -Werror" \
		LDFLAGS="$(TARGET_LDFLAGS)" EXTRA_CPPFLAGS="$(TARGET_CPPFLAGS)"
endef

define Package/homeagent-agent-openwrt/install
	$(INSTALL_DIR) $(1)/usr/sbin $(1)/etc/init.d $(1)/etc/homeagent
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/homeagent-agent-openwrt $(1)/usr/sbin/homeagent-agent-openwrt
	$(INSTALL_BIN) ./files/homeagent-openwrt.init $(1)/etc/init.d/homeagent-openwrt
endef

$(eval $(call BuildPackage,homeagent-agent-openwrt))
