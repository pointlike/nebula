MAKEFLAGS += -r
objects := $(patsubst %.c,%.o,$(wildcard */*.c))
archives := $(addsuffix built-in.a,$(sort $(dir $(objects))))

# Record the targets whose recipes ran, without a logging process per file.
.PHONY: image edit
image: kernel.bin
	@echo $(sort $(built)) > built

kernel.bin: init.o $(archives)
	$(eval built += $@)
	@$(CC) -o $@ $^

.SECONDEXPANSION:
$(archives): $$(filter $$(@D)/%,$$(objects))
	$(eval built += $@)
	@$(AR) rcs $@ $^

init.o $(objects): %.o: %.c include/config.h
	$(eval built += $@)
	@$(CC) -std=c99 -O2 -pipe -Iinclude -MMD -MP -c $< -o $@

include/config.h: Makefile
	@echo '#define CONFIG_PAGE_SHIFT $(PAGE_SHIFT)' > $@

# Only compiler-generated dependencies connect this header to its consumers.
edit:
	@echo '#define WEIGHT 100u' > arch/local.h

ifneq ($(MAKECMDGOALS),edit)
-include init.d $(objects:.o=.d)
endif
