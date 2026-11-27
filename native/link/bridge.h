#pragma once
#include "link.h"
#include "wasi.h"
#include <stdint.h>

unsigned char *link_buffer(wasmModuleInstance *i, U32 offset, U32 length);
void link_shutdown_db(void);
void link_ui_tick(void);
void link_shutdown_tls(void);

void link_diagnostic(const char *format, ...);
