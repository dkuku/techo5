# Out-of-tree build Makefile for TAS57XX (TAS5731) codec module
# Usage: make KDIR=/path/to/kernel/build CROSS_COMPILE=arm-linux-gnueabihf-
#
# For Buildroot: the .mk file handles KDIR and CROSS_COMPILE automatically.

KDIR ?= /lib/modules/$(shell uname -r)/build
PWD := $(shell pwd)

default:
	$(MAKE) -C $(KDIR) M=$(PWD) modules

clean:
	$(MAKE) -C $(KDIR) M=$(PWD) clean

install:
	$(MAKE) -C $(KDIR) M=$(PWD) modules_install

.PHONY: default clean install
