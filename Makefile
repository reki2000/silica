CC ?= clang
STD ?= gnu11
CFLAGS ?= -O2 -Wall -Wextra -Wno-unused-parameter -Wno-unused-function
LDFLAGS ?= -lm

.PHONY: all build bootstrap update-bootstrap bootstrap-debug clean-bootstrap \
        test-runner test test-selfhost test-selfhost-debug test-unit test-matrix \
        test-fmt test-fuzz test-difffuzz test-coverage update-snapshots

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
	rm -f bin/slc bin/slc0 bin/slc1 bin/slc1_debug bin/slc2 bin/slctest bin/s1_port.c bin/s2_port.c bin/s2_port.o bin/s3_port.c

test-runner:
	@if [ ! -x bin/slc2 ]; then $(MAKE) bootstrap; fi
	./bin/slc2 build -O2 tools/slctest -o bin/slctest

test: test-selfhost

test-selfhost: test-runner
	./bin/slctest all --slc ./bin/slc2

test-selfhost-debug: bootstrap-debug test-runner
	./bin/slctest unit --slc ./bin/slc1_debug

test-unit: test-runner
	./bin/slctest unit --slc ./bin/slc2

test-matrix: test-runner
	./bin/slctest matrix --slc ./bin/slc2

test-fmt: test-runner
	./bin/slctest fmt --slc ./bin/slc2

test-fuzz: test-runner
	./bin/slctest fuzz --slc ./bin/slc2 --fuzz-iters $${FUZZ_ITERS:-200}

test-difffuzz: test-runner
	./bin/slctest diff-fuzz --slc ./bin/slc2 --diff-iters $${DIFF_ITERS:-50}

test-coverage: test-runner
	./bin/slctest coverage --slc ./bin/slc2

update-snapshots: test-runner
	./bin/slctest unit --slc ./bin/slc2 --update-snapshots
