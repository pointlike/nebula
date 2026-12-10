#include <stdio.h>
#include <string.h>

#include "config.h"

int main(int argc, char **argv) {
    printf("Hello from %s!\n", MODE);
    return argc == 2 && strcmp(argv[1], MODE) == 0 ? 0 : 1;
}
