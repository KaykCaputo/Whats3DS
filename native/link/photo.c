#include "bridge.h"
#include "view.h"
#include <stdio.h>
#include <jpeglib.h>
#include <setjmp.h>
#include <stdlib.h>
#include <string.h>
#include <3ds.h>
#include <fcntl.h>
#include <sys/stat.h>
#include <unistd.h>

typedef struct {
    struct jpeg_error_mgr base;
    jmp_buf failed;
} PhotoError;

static void photo_error(j_common_ptr decoder) {
    PhotoError *error = (PhotoError *)decoder->err;
    char message[JMSG_LENGTH_MAX];
    decoder->err->format_message(decoder, message);
    link_diagnostic("JPEG codec: %s\n", message);
    longjmp(error->failed, 1);
}

// Write tightly packed RGBA, scaled to fit the caller's display box.
static U32 decode_photo(FILE *file, const uint8_t *data, size_t length,
                        uint8_t *pixels, U32 max_width, U32 max_height, bool rgb565) {
    struct jpeg_decompress_struct *decoder = calloc(1, sizeof *decoder);
    if (!decoder) return 0;

    PhotoError error;
    decoder->err = jpeg_std_error(&error.base);
    error.base.error_exit = photo_error;
    if (setjmp(error.failed)) {
        jpeg_destroy_decompress(decoder);
        free(decoder);
        return 0;
    }

    U32 result = 0;
    jpeg_create_decompress(decoder);
    // Progressive JPEG needs full coefficient buffers even at a reduced size.
    decoder->mem->max_memory_to_use = 256L << 10;
    if (file) jpeg_stdio_src(decoder, file);
    else jpeg_mem_src(decoder, data, length);
    if (jpeg_read_header(decoder, TRUE) != JPEG_HEADER_OK ||
        decoder->image_width > 8192 || decoder->image_height > 8192)
        goto done;

    bool cmyk = decoder->jpeg_color_space == JCS_CMYK || decoder->jpeg_color_space == JCS_YCCK;
    decoder->out_color_space = cmyk ? JCS_CMYK : JCS_EXT_RGBA;
    decoder->scale_denom = 8;
    U32 width = decoder->image_width, height = decoder->image_height;
    if (width > max_width) {
        height = (height * max_width + width / 2) / width;
        width = max_width;
    }
    if (height > max_height) {
        width = (width * max_height + height / 2) / height;
        height = max_height;
    }
    if (!width) width = 1;
    if (!height) height = 1;
    for (unsigned numerator = 1; numerator <= 8; ++numerator) {
        decoder->scale_num = numerator;
        jpeg_calc_output_dimensions(decoder);
        if (decoder->output_width >= width && decoder->output_height >= height)
            break;
    }
    if (decoder->output_width > 2048 || decoder->output_height > 2048 ||
        !jpeg_start_decompress(decoder))
        goto done;

    JSAMPARRAY scanline = decoder->mem->alloc_sarray((j_common_ptr)decoder,
                                  JPOOL_IMAGE, decoder->output_width * 4, 1);
    U32 y = 0;
    while (decoder->output_scanline < decoder->output_height) {
        U32 row_number = decoder->output_scanline;
        if (jpeg_read_scanlines(decoder, scanline, 1) != 1) goto done;
        if (y == height || row_number != y * decoder->output_height / height)
            continue;
        for (U32 x = 0; x < width; ++x) {
            const uint8_t *source = scanline[0] + (x * decoder->output_width / width) * 4;
            uint8_t rgba[4];
            if (cmyk) {
                for (unsigned c = 0; c < 3; ++c) {
                    unsigned component = decoder->saw_Adobe_marker ? source[c] : 255 - source[c];
                    unsigned black = decoder->saw_Adobe_marker ? source[3] : 255 - source[3];
                    rgba[c] = (component * black + 127) / 255;
                }
                rgba[3] = 255;
            } else {
                memcpy(rgba, source, 4);
            }
            if (rgb565) {
                ((uint16_t *)pixels)[y * width + x] =
                    (rgba[0] & 0xf8) << 8 | (rgba[1] & 0xfc) << 3 | rgba[2] >> 3;
            } else {
                memcpy(pixels + (y * width + x) * 4, rgba, 4);
            }
        }
        ++y;
    }
    if (y == height && jpeg_finish_decompress(decoder))
        result = width << 16 | height;
done:
    jpeg_destroy_decompress(decoder);
    free(decoder);
    return result;
}

static bool photo_thumbnail(FILE *file, const uint8_t *data, size_t length, uint8_t *rgba) {
    // Gallery and conversation thumbnails run on the guest thread and reuse
    // the same reserved native output while history owns its Go budget.
    static uint8_t pixels[VIEW_MEDIA_SIDE * VIEW_MEDIA_SIDE * 4];
    U32 size = decode_photo(file, data, length, pixels, VIEW_MEDIA_SIDE, VIEW_MEDIA_SIDE, false);
    if (!size) return false;
    unsigned width = size >> 16, height = size & 0xffff;
    unsigned left = (VIEW_MEDIA_SIDE - width) / 2, top = (VIEW_MEDIA_SIDE - height) / 2;
    memset(rgba, 0, sizeof pixels);
    for (unsigned y = 0; y < height; ++y)
        memcpy(rgba + ((top + y) * VIEW_MEDIA_SIDE + left) * 4, pixels + y * width * 4, width * 4);
    return true;
}

bool link_photo_thumbnail(const char *path, uint8_t *rgba) {
    FILE *file = fopen(path, "rb");
    if (!file) return false;
    bool ok = photo_thumbnail(file, NULL, 0, rgba);
    fclose(file);
    return ok;
}

U32 i3_ctr13_thumbnailjpeg(wasmModuleInstance *i, U32 source, U32 length, U32 output) {
    if (length < 2 || length > (1u << 20)) return 0;
    const uint8_t *data = link_buffer(i, source, length);
    uint8_t *rgba = link_buffer(i, output, VIEW_MEDIA_SIDE * VIEW_MEDIA_SIDE * 4);
    return photo_thumbnail(NULL, data, length, rgba);
}

bool link_encode_camera(const uint16_t *frame, unsigned width, unsigned height,
                        uint8_t **jpeg, unsigned long *length) {
    struct jpeg_compress_struct *encoder = calloc(1, sizeof *encoder);
    if (!encoder) return false;
    PhotoError error;
    encoder->err = jpeg_std_error(&error.base);
    error.base.error_exit = photo_error;
    if (setjmp(error.failed)) {
        jpeg_destroy_compress(encoder);
        free(encoder);
        free(*jpeg);
        *jpeg = NULL;
        *length = 0;
        return false;
    }
    jpeg_create_compress(encoder);
    jpeg_mem_dest(encoder, jpeg, length);
    encoder->image_width = width;
    encoder->image_height = height;
    encoder->input_components = 3;
    encoder->in_color_space = JCS_RGB;
    jpeg_set_defaults(encoder);
    jpeg_set_quality(encoder, 87, TRUE);
    jpeg_start_compress(encoder, TRUE);
    JSAMPARRAY row = encoder->mem->alloc_sarray((j_common_ptr)encoder, JPOOL_IMAGE, width * 3, 1);
    while (encoder->next_scanline < height) {
        const uint16_t *source = frame + encoder->next_scanline * width;
        for (unsigned x = 0; x < width; ++x) {
            row[0][x * 3] = ((source[x] >> 11) & 31) * 255 / 31;
            row[0][x * 3 + 1] = ((source[x] >> 5) & 63) * 255 / 63;
            row[0][x * 3 + 2] = (source[x] & 31) * 255 / 31;
        }
        jpeg_write_scanlines(encoder, row, 1);
    }
    jpeg_finish_compress(encoder);
    jpeg_destroy_compress(encoder);
    free(encoder);
    return true;
}

static U32 display_jpeg(FILE *file,const uint8_t *data,U32 length) {
    uint16_t *pixels = malloc(VIEWER_WIDTH * VIEWER_HEIGHT * sizeof *pixels);
    if (!pixels) return 0;
    U32 size = decode_photo(file, data, length, (uint8_t *)pixels, VIEWER_WIDTH, VIEWER_HEIGHT, true);
    if (size) link_submit_viewer(pixels, size >> 16, size & 0xffff);
    else free(pixels);
    return size;
}

U32 link_display_jpeg(FILE *file) {
    return display_jpeg(file,NULL,0);
}

U32 i3_ctr10_decodejpeg(wasmModuleInstance *i,U32 source,U32 length) {
    if (length < 2 || length > (2u << 20)) return 0;
    return display_jpeg(NULL,link_buffer(i,source,length),length);
}

U32 i3_ctr9_savephoto(wasmModuleInstance *i, U32 ptr, U32 length, U32 format) {
    static unsigned sequence;
    static const char *const extensions[] = {NULL, "jpg", "png", "webp"};
    if (!length || length > (2u << 20) || format == 0 || format >= 4) return 0;
    const char *folder = "sdmc:/3ds/whats3ds/photos";
    mkdir(folder, 0777);
    char path[96];
    snprintf(path, sizeof path, "%s/Whats3DS-%llu-%u.%s", folder,
             (unsigned long long)osGetTime(), ++sequence, extensions[format]);
    int fd = open(path, O_WRONLY | O_CREAT | O_EXCL, 0666);
    if (fd < 0) return 0;
    const uint8_t *data = link_buffer(i, ptr, length);
    size_t written = 0;
    while (written < length) {
        ssize_t count = write(fd, data + written, length - written);
        if (count <= 0) break;
        written += count;
    }
    if (close(fd) == 0 && written == length) return 1;
    unlink(path);
    return 0;
}
