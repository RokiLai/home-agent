VERSION ?= v0.6.37
ARCH ?= $(shell uname -m | sed -e 's/^x86_64$$/amd64/' -e 's/^aarch64$$/arm64/' -e 's/^armv.*/arm/' -e 's/^mipsel$$/mipsle/')
OUT ?= homeagent-agent-openwrt
CPPFLAGS += -D_POSIX_C_SOURCE=200809L -D_DEFAULT_SOURCE -D_DARWIN_C_SOURCE -DHA_VERSION='"$(VERSION)"' -DHA_ARCH='"$(ARCH)"' $(EXTRA_CPPFLAGS)
CFLAGS += -std=c11 -Os -Wall -Wextra -Werror
LDLIBS += -lcurl -ljson-c
SOURCES = main.c io.c reports.c runtime.c events.c commands.c claim.c keys.c upgrade.c package.c

all:
	$(CC) $(CPPFLAGS) $(CFLAGS) $(LDFLAGS) -o "$(OUT)" $(SOURCES) $(LDLIBS)

.PHONY: all
