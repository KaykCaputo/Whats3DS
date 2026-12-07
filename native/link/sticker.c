#include "bridge.h"
#include "view.h"
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>
#include <webp/decode.h>

U32 i3_ctr15_stickerfavorite(wasmModuleInstance *i, U32 op, U32 hash_ptr, U32 data_ptr, U32 length) {
    static const char directory[] = "sdmc:/3ds/whats3ds/stickers/favorites";
    static const char hex[] = "0123456789abcdef";
    const uint8_t *hash = link_buffer(i, hash_ptr, 32);
    char path[sizeof directory + 1 + 64 + sizeof ".webp"];
    size_t at = strlen(directory);
    memcpy(path, directory, at);
    path[at++] = '/';
    for (unsigned n = 0; n < 32; ++n) {
        path[at++] = hex[hash[n] >> 4];
        path[at++] = hex[hash[n] & 15];
    }
    memcpy(path + at, ".webp", sizeof ".webp");
    struct stat st;
    if (op == 0)
        return stat(path, &st) == 0 && S_ISREG(st.st_mode) && st.st_size >= 12 &&
            st.st_size <= (512u << 10) ? (U32)st.st_size : 0;
    if (length < 12 || length > (512u << 10)) return 0;
    uint8_t *data = link_buffer(i, data_ptr, length);
    if (op == 1) {
        FILE *file = fopen(path, "rb");
        if (!file) return 0;
        bool complete = fread(data, 1, length, file) == length && fgetc(file) == EOF;
        fclose(file);
        return complete ? length : 0;
    }
    if (op != 2) return 0;
    if (stat(path, &st) == 0 && st.st_size == length) return length;
    mkdir("sdmc:/3ds/whats3ds/stickers", 0777);
    mkdir(directory, 0777);
    char temp[sizeof path + sizeof ".tmp"];
    snprintf(temp, sizeof temp, "%s.tmp", path);
    FILE *file = fopen(temp, "wb");
    if (!file) return 0;
    bool complete = fwrite(data, 1, length, file) == length;
    if (fclose(file) != 0) complete = false;
    if (complete && rename(temp, path) == 0) return length;
    unlink(temp);
    return 0;
}

U32 i3_ctr12_stickerframe(wasmModuleInstance *i, U32 source, U32 length,
                          U32 output, U32 width, U32 height) {
    if (!length || length > (512u << 10) + 32 ||
        !width || width > VIEW_MEDIA_SIDE || !height || height > VIEW_MEDIA_SIDE)
        return 0;
    const uint8_t *data = link_buffer(i, source, length);
    const U32 stride = VIEW_MEDIA_SIDE * 4;
    const U32 size = (height - 1) * stride + width * 4;
    uint8_t *rgba = link_buffer(i, output, size);
    WebPDecoderConfig config;
    if (!WebPInitDecoderConfig(&config)) return 0;
    VP8StatusCode status = WebPGetFeatures(data, length, &config.input);
    if (status != VP8_STATUS_OK || config.input.width > 800 ||
        config.input.height > 800 || config.input.has_animation) {
        link_diagnostic("Sticker WebP header: status=%d size=%u\n", status, (unsigned)length);
        return 0;
    }
    config.options.use_scaling = 1;
    config.options.scaled_width = width;
    config.options.scaled_height = height;
    config.output.colorspace = MODE_RGBA;
    status = WebPDecode(data, length, &config);
    if (status == VP8_STATUS_OK) {
        for (U32 y = 0; y < height; ++y)
            memcpy(rgba + y * stride, config.output.u.RGBA.rgba + y * config.output.u.RGBA.stride, width * 4);
    }
    WebPFreeDecBuffer(&config.output);
    if (status == VP8_STATUS_OK) return 1;

    // Some frame layouts fail the scaling path. Decode into native memory
    // and sample the small output when the decoder can allocate the source.
    int source_w, source_h;
    uint8_t *full = status != VP8_STATUS_OUT_OF_MEMORY
        ? WebPDecodeRGBA(data, length, &source_w, &source_h) : NULL;
    if (full) {
        for (U32 y = 0; y < height; ++y) {
            U32 sy = (2 * y + 1) * (U32)source_h / (2 * height);
            for (U32 x = 0; x < width; ++x) {
                U32 sx = (2 * x + 1) * (U32)source_w / (2 * width);
                memcpy(rgba + y * stride + x * 4, full + (sy * (U32)source_w + sx) * 4, 4);
            }
        }
        WebPFree(full);
        return 1;
    }
    link_diagnostic("Sticker WebP decode: status=%d source=%dx%d output=%ux%u\n",
                    status, config.input.width, config.input.height, (unsigned)width, (unsigned)height);
    return 0;
}
