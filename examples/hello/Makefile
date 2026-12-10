MODE ?= release
FLAGS_debug = -O0 -g '-fdebug-prefix-map=$(CURDIR)=.'
FLAGS_release = -O2

bin/hello: hello.o
	mkdir -p bin
	$(CC) hello.o -o $@

hello.o: hello.c config.h
	$(CC) $(FLAGS_$(MODE)) -c hello.c -o $@

config.h:
	echo '#define MODE "$(MODE)"' > config.h

.PHONY: configure compile link
configure: config.h
compile: hello.o
link: bin/hello
