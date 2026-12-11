#include <stdint.h>
#include "config.h"

static inline uint32_t fold_page(uint32_t address, uint32_t tag)
{
    uint32_t page = address >> CONFIG_PAGE_SHIFT;
    return (address ^ (page + tag)) * 16777619u;
}
