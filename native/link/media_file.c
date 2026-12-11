#include "bridge.h"
#include "view.h"
#include <3ds.h>
#include <fcntl.h>
#include <stdio.h>
#include <unistd.h>

static int spool = -1;
static int history_spool = -1;
static off_t spool_offset, history_offset;
static const char history_path[] = "sdmc:/3ds/whats3ds/history.tmp";
static const char spool_path[] = "sdmc:/3ds/whats3ds/media.tmp";
U32 i3_ctr9_mediafile(wasmModuleInstance *i, U32 op, U32 ptr, U32 size, U32 position) {
    const bool history = (op & 0x100) != 0;
    op &= ~0x100u;
    int *fd = history ? &history_spool : &spool;
    off_t *offset = history ? &history_offset : &spool_offset;
    const char *path = history ? history_path : spool_path;
    const U32 limit = history ? (3u << 20) + 64 : (8u << 20) + 64;
    if (history && op > 4) return UINT32_MAX;
    switch (op) {
    case 0:
        if (*fd >= 0) close(*fd);
        *fd = open(path, O_CREAT | O_TRUNC | O_RDWR, 0600);
        *offset = 0;
        return *fd < 0 ? UINT32_MAX : 0;
    case 1: case 2: {
        if (*fd < 0 || position > limit || size > limit - position)
            return UINT32_MAX;
        if (*offset != (off_t)position && lseek(*fd, position, SEEK_SET) < 0)
            return UINT32_MAX;
        void *data = link_buffer(i, ptr, size);
        ssize_t count = op == 1 ? read(*fd, data, size) : write(*fd, data, size);
        *offset = count < 0 ? -1 : (off_t)position + count;
        return count < 0 ? UINT32_MAX : (U32)count;
    }
    case 3:
        return *fd < 0 || size > limit || ftruncate(*fd, size) != 0 ? UINT32_MAX : 0;
    case 4:
        if (*fd >= 0) close(*fd);
        *fd = -1;
        unlink(path);
        return 0;
    case 9: {
        if (spool < 0) return 0;
        FILE *original = fopen(spool_path, "rb");
        if (!original) return 0;
        unsigned char magic[8];
        U32 result = UINT32_MAX;
        if (fread(magic, 1, sizeof magic, original) != sizeof magic || fseek(original, 0, SEEK_SET)) {
            result = 0;
        } else if (magic[0] == 0xff && magic[1] == 0xd8) {
            result = link_display_jpeg(original);
        } else if (magic[0] == 0x89 && magic[1] == 'P' && magic[2] == 'N' && magic[3] == 'G') {
            result = link_display_png(original);
            if (!result) result = UINT32_MAX;
        }
        fclose(original);
        return result;
    }
    case 10: {
        if (spool < 0 || size != VIEW_MEDIA_SIDE * VIEW_MEDIA_SIDE * 4) return 0;
        FILE *original = fopen(spool_path, "rb");
        if (!original) return 0;
        int first = fgetc(original);
        int second = fgetc(original);
        rewind(original);
        uint8_t *pixels = link_buffer(i, ptr, size);
        bool ok = false;
        if (first == 0xff && second == 0xd8)
            ok = link_photo_thumbnail(spool_path, pixels);
        else if (first == 0x89 && second == 'P')
            ok = link_png_thumbnail(original, pixels);
        fclose(original);
        return ok;
    }
    default: return UINT32_MAX;
    }
}
