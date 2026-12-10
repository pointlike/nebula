MODE ?= release
FLAGS_debug = -O0 -g
FLAGS_release = -O2

bin/hello: hello.c
	mkdir -p bin
	echo '#define MODE "$(MODE)"' > config.h
	$(CC) $(FLAGS_$(MODE)) -o $@ hello.c
