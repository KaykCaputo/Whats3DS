#pragma once
#include <stdbool.h>
#include <stddef.h>

void lid_load(void);
bool lid_alerts(void);
bool lid_save_alerts(bool on);

void lid_start(void);
void lid_poll(void);
void lid_stop(void);
void lid_suspend(void);
void lid_notify(const char *name, size_t len, unsigned hash);

bool lid_is_closed(void);
