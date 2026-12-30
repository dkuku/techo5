################################################################################
#
# tas57xx - TAS5731 audio codec kernel module
#
################################################################################

TAS57XX_VERSION = 1.0
TAS57XX_SITE = $(BR2_EXTERNAL_AETHER_CONE_PATH)/package/tas57xx
TAS57XX_SITE_METHOD = local
TAS57XX_LICENSE = GPL-2.0
TAS57XX_LICENSE_FILES = tas57xx.c

TAS57XX_DEPENDENCIES = linux

define TAS57XX_BUILD_CMDS
	$(MAKE) -C $(LINUX_DIR) M=$(@D) \
		ARCH=$(KERNEL_ARCH) \
		CROSS_COMPILE="$(TARGET_CROSS)" \
		modules
endef

define TAS57XX_INSTALL_TARGET_CMDS
	$(MAKE) -C $(LINUX_DIR) M=$(@D) \
		ARCH=$(KERNEL_ARCH) \
		INSTALL_MOD_PATH=$(TARGET_DIR) \
		modules_install
endef

$(eval $(generic-package))
