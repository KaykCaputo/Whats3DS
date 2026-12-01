#include "bridge.h"
#include "view.h"
#include <stdio.h>
#include <jpeglib.h>
#include <setjmp.h>
#include <stdlib.h>
#include <string.h>

typedef struct {
    struct jpeg_error_mgr base;
    jmp_buf failed;
} PhotoError;

static void photo_error(j_common_ptr decoder) {
    PhotoError *error = (PhotoError *)decoder->err;
    longjmp(error->failed, 1);
}

U32 i3_ctr10_decodejpeg(wasmModuleInstance *i, U32 source, U32 length,
                          U32 output, U32 capacity) {
    if (length < 2 || length > (2u << 20) ||
        capacity != VIEWER_WIDTH * VIEWER_HEIGHT * 4) return 0;
    const unsigned char *data = link_buffer(i, source, length);
    unsigned char *pixels = link_buffer(i, output, capacity);
    struct jpeg_decompress_struct *decoder = calloc(1, sizeof *decoder);
    if (!decoder) return 0;

    PhotoError error;
    decoder->err = jpeg_std_error(&error.base);
    error.base.error_exit = photo_error;
    if (setjmp(error.failed)) {
        jpeg_destroy_decompress(decoder);
        free(decoder);
        link_diagnostic("Original JPEG could not be decoded within the display budget\n");
        return 0;
    }

    U32 result = 0;
    jpeg_create_decompress(decoder);
    // Progressive files still need coefficient storage. Fatal codec errors,
    // including allocation failures, return to the preview path above.
    decoder->mem->max_memory_to_use = 6L << 20;
    jpeg_mem_src(decoder, data, length);
    if (jpeg_read_header(decoder, TRUE) != JPEG_HEADER_OK ||
        decoder->image_width > 8192 || decoder->image_height > 8192)
        goto done;

    decoder->out_color_space = JCS_EXT_RGBA;
    decoder->scale_denom = 8;
    for (unsigned numerator = 8; numerator >= 1; --numerator) {
        decoder->scale_num = numerator;
        jpeg_calc_output_dimensions(decoder);
        if (decoder->output_width <= VIEWER_WIDTH &&
            decoder->output_height <= VIEWER_HEIGHT)
            break;
    }
    if (decoder->output_width > 1024 || decoder->output_height > 1024 ||
        !jpeg_start_decompress(decoder))
        goto done;

    U32 width = decoder->output_width;
    U32 height = decoder->output_height;
    if (width > VIEWER_WIDTH) {
        height = (height * VIEWER_WIDTH + width / 2) / width;
        if (!height) height = 1;
        width = VIEWER_WIDTH;
    }
    if (height > VIEWER_HEIGHT) {
        width = (width * VIEWER_HEIGHT + height / 2) / height;
        height = VIEWER_HEIGHT;
        if (!width) width = 1;
    }
    unsigned char scanline[1024 * 4];
    U32 y = 0;
    while (decoder->output_scanline < decoder->output_height) {
        U32 row_number = decoder->output_scanline;
        JSAMPROW row = scanline;
        if (jpeg_read_scanlines(decoder, &row, 1) != 1) goto done;
        if (y == height || row_number != y * decoder->output_height / height)
            continue;
        for (U32 x = 0; x < width; ++x) {
            U32 source_x = x * decoder->output_width / width;
            memcpy(pixels + (y * width + x) * 4, row + source_x * 4, 4);
        }
        ++y;
    }
    if (jpeg_finish_decompress(decoder))
        result = width << 16 | height;
done:
    jpeg_destroy_decompress(decoder);
    free(decoder);
    return result;
}
