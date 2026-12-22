// Host fixture for the Old 2DS decoder. Run after generating the console
// headers with make build, using make -f native/link/Makefile test-sticker.
#include "bridge.h"
#include "view.h"
#include <assert.h>
#include <stdlib.h>
#include <string.h>

enum { source_capacity = 1024 };
static unsigned char memory[source_capacity + VIEW_MEDIA_SIDE * VIEW_MEDIA_SIDE * 4];
static size_t length;
static bool allow_linear, allow_large;
static void *scratch;

unsigned char *link_buffer(wasmModuleInstance *i, U32 offset, U32 length) {
    assert(offset <= sizeof memory && length <= sizeof memory - offset);
    return memory + offset;
}
void link_diagnostic(const char *format, ...) {}

void *limited_malloc(size_t size) {
    return allow_large || size < 512 * 1024 ? malloc(size) : NULL;
}
void *linearAlloc(size_t size) {
    if (!allow_linear || scratch || size > 2176000) return NULL;
    return scratch = malloc(size);
}
void linearFree(void *ptr) {
    assert(ptr && ptr == scratch);
    free(ptr);
    scratch = NULL;
}

static bool decode(unsigned width) {
    memset(memory + source_capacity, 0, sizeof memory - source_capacity);
    bool ok = i3_ctr12_stickerframe(NULL, 0, length, source_capacity, width, 48);
    assert(!scratch);
    if (ok) {
        for (unsigned y = 0; y < 48; y++)
            for (unsigned x = 0; x < 48; x++)
                // The source gradient has constant blue and alpha.
                assert(memory[source_capacity + 4*(48*y+x) + 2] == (x < width ? 255 : 0));
    }
    return ok;
}

int main(void) {
    FILE *file = fopen("internal/inbox/testdata/sticker_lossless_512.webp", "rb");
    assert(file);
    length = fread(memory, 1, source_capacity, file);
    assert(length && feof(file));
    fclose(file);
    assert(!decode(48));
    allow_linear = true;
    for (unsigned i = 0; i < 24; i++) assert(decode(i % 2 ? 48 : 31));
    allow_linear = false;
    allow_large = true;
    assert(decode(48));
}
