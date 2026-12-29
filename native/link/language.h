#pragma once
#include <stdbool.h>
#include <stddef.h>

void language_load(void);
bool language_step(int direction);
const char *language_name(void);
const char *console_tr(const char *source);
const char *tr(const char *source);
void translate_status(char *out, size_t size, const char *source);
const char *media_text(const char *body, char *out, size_t size);
const char *chat_name(const char *name);
