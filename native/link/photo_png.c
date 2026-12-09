#include "bridge.h"
#include "view.h"
#include <png.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct {
    FILE *file;
    const uint8_t *next;
    size_t left;
    uint8_t *row;
    uint16_t *pixels;
    uint8_t *thumbnail;
} PhotoPNG;

static void read_png(png_structp png, png_bytep result, size_t length) {
    PhotoPNG *photo = png_get_io_ptr(png);
    if (photo->file) {
        if (fread(result, 1, length, photo->file) != length) png_error(png, "Truncated photo");
        return;
    }
    if (length > photo->left) png_error(png, "Truncated photo");
    memcpy(result, photo->next, length);
    photo->next += length;
    photo->left -= length;
}

static void fail_png(png_structp png, png_const_charp message) {
    link_diagnostic("PNG codec: %s\n", message);
    png_longjmp(png, 1);
}

static U32 decode_png(png_structp png, png_infop info, PhotoPNG *photo) {
    if (setjmp(png_jmpbuf(png))) return 0;
    png_set_read_fn(png, photo, read_png);
    png_set_user_limits(png, 8192, 8192);
    png_set_chunk_malloc_max(png, 128 << 10);
    png_set_chunk_cache_max(png, 16);
    png_read_info(png, info);
    U32 width = png_get_image_width(png, info), height = png_get_image_height(png, info);
    int depth = png_get_bit_depth(png, info), color = png_get_color_type(png, info);
    if (!width || !height || png_get_interlace_type(png, info) != PNG_INTERLACE_NONE)
        return 0;
    if (depth == 16) png_set_strip_16(png);
    if (color == PNG_COLOR_TYPE_PALETTE) png_set_palette_to_rgb(png);
    if (color == PNG_COLOR_TYPE_GRAY && depth < 8) png_set_expand_gray_1_2_4_to_8(png);
    if (color == PNG_COLOR_TYPE_GRAY || color == PNG_COLOR_TYPE_GRAY_ALPHA) png_set_gray_to_rgb(png);
    if (png_get_valid(png, info, PNG_INFO_tRNS)) png_set_tRNS_to_alpha(png);
    else if (!(color & PNG_COLOR_MASK_ALPHA)) png_set_add_alpha(png, 255, PNG_FILLER_AFTER);
    png_read_update_info(png, info);
    if (png_get_rowbytes(png, info) != width * 4) return 0;

    U32 max_w = photo->thumbnail ? VIEW_MEDIA_SIDE : VIEWER_WIDTH;
    U32 max_h = photo->thumbnail ? VIEW_MEDIA_SIDE : VIEWER_HEIGHT;
    U32 w = width > max_w ? max_w : width;
    U32 h = height > max_h ? max_h : height;
    if (w * height > h * width) w = (h * width + height / 2) / height;
    else h = (w * height + width / 2) / width;
    if (!w) w = 1;
    if (!h) h = 1;
    photo->row = malloc(width * 4);
    if (photo->thumbnail)
        memset(photo->thumbnail, 0, VIEW_MEDIA_SIDE * VIEW_MEDIA_SIDE * 4);
    else
        photo->pixels = malloc(w * h * sizeof *photo->pixels);
    if (!photo->row || (!photo->thumbnail && !photo->pixels)) return 0;
    U32 y = 0;
    for (U32 sy = 0; sy < height; ++sy) {
        png_read_row(png, photo->row, NULL);
        if (y >= h || sy != y * height / h) continue;
        for (U32 x = 0; x < w; ++x) {
            const uint8_t *p = photo->row + (x * width / w) * 4;
            if (photo->thumbnail) {
                U32 index = (y + (VIEW_MEDIA_SIDE - h) / 2) * VIEW_MEDIA_SIDE +
                            x + (VIEW_MEDIA_SIDE - w) / 2;
                memcpy(photo->thumbnail + index * 4, p, 4);
                continue;
            }
            unsigned alpha = p[3];
            unsigned r = (p[0] * alpha + 16 * (255 - alpha)) / 255;
            unsigned g = (p[1] * alpha + 26 * (255 - alpha)) / 255;
            unsigned b = (p[2] * alpha + 34 * (255 - alpha)) / 255;
            photo->pixels[y * w + x] = (r & 248) << 8 | (g & 252) << 3 | b >> 3;
        }
        ++y;
    }
    return w << 16 | h;
}

static U32 read_photo_png(PhotoPNG *photo) {
    png_structp png = png_create_read_struct(PNG_LIBPNG_VER_STRING, NULL, fail_png, NULL);
    if (!png) return 0;
    png_infop info = png_create_info_struct(png);
    U32 size = info ? decode_png(png, info, photo) : 0;
    png_destroy_read_struct(&png, info ? &info : NULL, NULL);
    free(photo->row);
    return size;
}

static U32 display_png(PhotoPNG *photo) {
    U32 size = read_photo_png(photo);
    if (size) link_submit_viewer(photo->pixels, size >> 16, size & 0xffff);
    else free(photo->pixels);
    return size;
}

bool link_png_thumbnail(FILE *file, uint8_t *rgba) {
    PhotoPNG photo = {.file=file, .thumbnail=rgba};
    return read_photo_png(&photo) != 0;
}


U32 link_display_png(FILE *file) {
    PhotoPNG photo = {.file=file};
    return display_png(&photo);
}

U32 i3_ctr9_decodepng(wasmModuleInstance *i,U32 source,U32 length) {
    if (length < 8 || length > (2u << 20)) return 0;
    PhotoPNG photo = {.next=link_buffer(i,source,length),.left=length};
    return display_png(&photo);
}
