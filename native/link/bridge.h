#pragma once
#include "link.h"
#include "wasi.h"
#include <stdint.h>
#include <stdbool.h>

unsigned char *link_buffer(wasmModuleInstance *i, U32 offset, U32 length);
void link_shutdown_db(void);
void link_update_init(const char *launch_path);
const char *link_update_finish(bool apply);
void link_ui_tick(void);
bool link_shutdown_tls(bool system_close);

void link_diagnostic(const char *format, ...);
