// Only the decoder archive uses these allocators. Lossless WebP can need a
// full source-sized working buffer even for a 48px scaled preview. On Old
// 3DS the native heap left after WASM and TLS may have no such free block.
#include <3ds/types.h>
#include <3ds/allocator/linear.h>
#include <stdlib.h>
#include <string.h>

typedef union {
    max_align_t alignment;
    bool linear;
} WebPAllocation;

void *sticker_malloc(size_t size) {
    if (size > SIZE_MAX - sizeof(WebPAllocation)) return NULL;
    size_t bytes = sizeof(WebPAllocation) + size;
    // Keep small allocations off the shared graphics/audio heap.
    WebPAllocation *block = size >= 128 * 1024 ? linearAlloc(bytes) : NULL;
    if (block) {
        block->linear = true;
    } else {
        block = malloc(bytes);
        if (!block) return NULL;
        block->linear = false;
    }
    return block + 1;
}

void *sticker_calloc(size_t count, size_t size) {
    if (size && count > SIZE_MAX / size) return NULL;
    void *data = sticker_malloc(count * size);
    if (data) memset(data, 0, count * size);
    return data;
}

void sticker_free(void *data) {
    if (!data) return;
    WebPAllocation *block = (WebPAllocation *)data - 1;
    if (block->linear) linearFree(block);
    else free(block);
}
