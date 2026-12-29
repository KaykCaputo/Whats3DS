#pragma once
#include "link.h"
#include "wasi.h"
#include <stdint.h>
#include <stdbool.h>
#include <stdio.h>

unsigned char *link_buffer(wasmModuleInstance *i, U32 offset, U32 length);
bool link_reserve_sqlite(void);
void link_shutdown_db(void);
void link_update_init(const char *launch_path);
const char *link_update_finish(bool apply);
void link_ui_tick(void);
bool link_shutdown_tls(uint64_t wait_ns);

void link_diagnostic(const char *format, ...);

void link_stop_audio(void);
void link_clear_attachment(void);
void link_reserve_microphone(void);
void link_release_microphone(void);
void link_submit_viewer(uint16_t *pixels, U32 width, U32 height);
void link_submit_camera_frame(const uint16_t *pixels, unsigned width, unsigned height);
U32 link_display_jpeg(FILE *file);
U32 link_display_png(FILE *file);
bool link_photo_thumbnail(const char *path, uint8_t *rgba);
bool link_png_thumbnail(FILE *file, uint8_t *rgba);
bool link_compact_jpeg(FILE *file, const uint8_t *data, size_t size, unsigned max_side,
                       int quality, uint8_t **jpeg, unsigned long *length);
bool link_encode_camera(const uint16_t *frame, unsigned width, unsigned height,
                        uint8_t **jpeg, unsigned long *length);
