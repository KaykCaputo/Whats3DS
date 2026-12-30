#pragma once
#include <stdbool.h>
#include <stddef.h>

enum { ALERT_MODE = 3, ALERT_OPEN = 1, ALERT_CLOSED = 2,
       ALERT_LED = 4, ALERT_NEWS = 8, ALERT_TEXT = 16 };

void lid_load(void);
unsigned lid_settings(void);
unsigned lid_services(void);
bool lid_save_alerts(unsigned settings);
unsigned lid_notify_flags(void);
void lid_start(void);
void lid_poll(void);
void lid_stop(void);
void lid_suspend(void);
unsigned lid_notify(const char *name, size_t len, unsigned hash, unsigned unread,
                    const char *preview, size_t size);
bool lid_is_closed(void);
