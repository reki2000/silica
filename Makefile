CC ?= clang
STD ?= gnu11
CFLAGS ?= -O2 -Wall -Wextra -Wno-unused-parameter -Wno-unused-function
LDFLAGS ?= -lm

.PHONY: all build bootstrap bootstrap-debug clean-bootstrap test test-selfhost test-selfhost-debug

all: bootstrap

build: bootstrap
	cp bin/slc2 bin/slc

bootstrap:
	@mkdir -p bin
	$(CC) -std=$(STD) $(CFLAGS) bootstrap/slc_boot.c $(LDFLAGS) -o bin/slc0
	./bin/slc0 build --emit-c --portable-c self -o bin/s1_port.c
	./bin/slc0 build self -o bin/slc1
	./bin/slc1 build --emit-c --portable-c self -o bin/s2_port.c
	./bin/slc1 build self -o bin/slc2
	diff -u bootstrap/slc_boot.c bin/s1_port.c
	diff -u bin/s1_port.c bin/s2_port.c
	@echo "Bootstrap fixed point verified (CC=$(CC)): bin/slc2"

bootstrap-debug: bootstrap
	./bin/slc1 build --debug self -o bin/slc1_debug
	./bin/slc1_debug --self-test
	@echo "Debug self-hosted compiler verified: bin/slc1_debug"

clean-bootstrap:
	rm -f bin/slc bin/slc0 bin/slc1 bin/slc1_debug bin/slc2 bin/s1_port.c bin/s2_port.c

test: test-selfhost

test-selfhost:
	@if [ ! -x bin/slc1 ]; then $(MAKE) bootstrap; fi
	./scripts/test-selfhost.sh ./bin/slc1

test-selfhost-debug: bootstrap-debug
	./scripts/test-selfhost.sh ./bin/slc1_debug
