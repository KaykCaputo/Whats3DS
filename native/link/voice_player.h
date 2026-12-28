#pragma once
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

bool voice_player_start(const uint8_t *data, size_t size);
void voice_player_stop(void);
unsigned voice_player_tick(void);
unsigned voice_player_toggle(void);
