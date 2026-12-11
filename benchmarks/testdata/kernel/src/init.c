#include <inttypes.h>
#include <stdio.h>

#define UNIT(name) uint32_t name(uint32_t);
#include "units.inc"
#undef UNIT

int main(void)
{
    uint32_t state = 0;
#define UNIT(name) state = name(state);
#include "units.inc"
    printf("%" PRIu32 "\n", state);
    return 0;
}
