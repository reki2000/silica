CC ?= clang
STD ?= gnu11
CFLAGS ?= -O2 -Wall -Wextra -Wno-unused-parameter -Wno-unused-function
LDFLAGS ?= -lm

.PHONY: all build bootstrap update-bootstrap bootstrap-debug clean-bootstrap test test-selfhost test-selfhost-debug

all: bootstrap

build: bootstrap
	cp bin/slc2 bin/slc

bootstrap:
	@mkdir -p bin
	$(CC) -std=$(STD) $(CFLAGS) bootstrap/slc_boot.c $(LDFLAGS) -o bin/slc0
	./bin/slc0 build self -o bin/slc1
	./bin/slc1 build --emit-c --portable-c self -o bin/s2_port.c
	./bin/slc1 build self -o bin/slc2
	./bin/slc2 build --emit-c --portable-c self -o bin/s3_port.c
	diff -u bin/s2_port.c bin/s3_port.c
	$(CC) -std=$(STD) $(CFLAGS) -c bin/s2_port.c -o bin/s2_port.o
	@echo "Bootstrap fixed point verified (CC=$(CC)): bin/slc2"

update-bootstrap: bootstrap
	cp bin/s2_port.c bootstrap/slc_boot.c
	@echo "Updated bootstrap/slc_boot.c from verified bin/s2_port.c"

bootstrap-debug: bootstrap
	./bin/slc2 build --debug self -o bin/slc1_debug
	./bin/slc1_debug --self-test
	@echo "Debug self-hosted compiler verified: bin/slc1_debug"

clean-bootstrap:
	rm -f bin/slc bin/slc0 bin/slc1 bin/slc1_debug bin/slc2 bin/s1_port.c bin/s2_port.c bin/s2_port.o bin/s3_port.c

test: test-selfhost

test-selfhost:
	@if [ ! -x bin/slc2 ]; then $(MAKE) bootstrap; fi
	./scripts/test-selfhost.sh ./bin/slc2

test-selfhost-debug: bootstrap-debug
	./scripts/test-selfhost.sh ./bin/slc1_debug
