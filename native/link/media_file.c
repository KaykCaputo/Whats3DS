#include "bridge.h"
#include "view.h"
#include "video_file.h"
#include "video.h"
#include <errno.h>
#include <stdatomic.h>
#include <sys/stat.h>
#include <3ds.h>
#include <fcntl.h>
#include <stdio.h>
#include <unistd.h>

static int video_spool = -1, copy_in = -1, copy_out = -1;
static off_t video_offset;
static bool video_ready;
static atomic_uint downloaded;

unsigned link_video_bytes(void) { return atomic_load(&downloaded); }

static void cancel_copy(void) {
    if (copy_in >= 0) close(copy_in);
    if (copy_out >= 0) close(copy_out);
    copy_in = copy_out = -1;
    unlink(VIDEO_PART);
}

void link_discard_video(void) {
    link_video_stop();
    cancel_copy();
    if (video_spool >= 0) close(video_spool);
    video_spool = -1;
    video_ready = false;
    atomic_store(&downloaded,0);
    if (unlink(VIDEO_PATH) && errno != ENOENT)
        link_diagnostic("Video cleanup failed: %d\n", errno);
}

static U32 copy_video(void) {
    if (!video_ready) return UINT32_MAX;
    if (copy_in < 0) {
        mkdir("sdmc:/3ds/whats3ds/videos", 0777);
        copy_in = open(VIDEO_PATH, O_RDONLY);
        copy_out = open(VIDEO_PART, O_WRONLY | O_CREAT | O_EXCL, 0600);
        if (copy_in < 0 || copy_out < 0) goto fail;
    }
    static unsigned char buffer[32768];
    ssize_t n = read(copy_in, buffer, sizeof buffer);
    if (n < 0) goto fail;
    if (n) {
        if (write(copy_out, buffer, n) != n) goto fail;
        return 1;
    }
    close(copy_in);
    copy_in = -1;
    int result = close(copy_out);
    copy_out = -1;
    if (result) goto fail;
    for (unsigned i = 0; i < 1000; ++i) {
        char path[88];
        struct stat st;
        snprintf(path, sizeof path, "sdmc:/3ds/whats3ds/videos/VID_%llu_%03u.mp4",
                 (unsigned long long)osGetTime(), i);
        if (stat(path, &st) == 0) continue;
        if (errno != ENOENT || rename(VIDEO_PART, path)) goto fail;
        return 0;
    }
fail:
    cancel_copy();
    return UINT32_MAX;
}

static int spool = -1;
static int history_spool = -1;
static off_t spool_offset, history_offset;
static const char history_path[] = "sdmc:/3ds/whats3ds/history.tmp";
static const char spool_path[] = "sdmc:/3ds/whats3ds/media.tmp";
U32 i3_ctr9_mediafile(wasmModuleInstance *i, U32 op, U32 ptr, U32 size, U32 position) {
    const bool history = (op & 0x100) != 0;
    const bool video = (op & 0x200) != 0;
    op &= ~0x300u;
    if (video) {
        switch (op) {
        case 0: link_discard_video(); break;
        case 4: link_discard_video(); return 0;
        case 5:
            if (video_spool < 0) return UINT32_MAX;
            video_ready = close(video_spool) == 0;
            link_diagnostic("Video spool closed=%d bytes=%u\n",video_ready,link_video_bytes());
            video_spool = -1;
            return video_ready ? 0 : UINT32_MAX;
        case 6: return copy_video();
        case 7: cancel_copy(); return 0;
        case 11: {
            bool enhanced = false;
            return R_SUCCEEDED(APT_CheckNew3DS(&enhanced)) ? enhanced : UINT32_MAX;
        }
        case 8: case 9: case 10:
            return video_ready ? link_video_control(op-8) : VIDEO_STOPPED;
        default: if (op > 3) return UINT32_MAX;
        }
    }
    int *fd = video ? &video_spool : history ? &history_spool : &spool;
    off_t *offset = video ? &video_offset : history ? &history_offset : &spool_offset;
    const char *path = video ? VIDEO_PATH : history ? history_path : spool_path;
    const U32 limit = history ? (3u << 20) + 64 : (8u << 20) + 64;
    if (history && op > 4) return UINT32_MAX;
    switch (op) {
    case 0:
        if (*fd >= 0) close(*fd);
        *fd = open(path, O_CREAT | O_TRUNC | O_RDWR, 0600);
        if (video && *fd < 0) link_diagnostic("Video spool open: %d\n",errno);
        *offset = 0;
        return *fd < 0 ? UINT32_MAX : 0;
    case 1: case 2: {
        if (*fd < 0 || position > limit || size > limit - position)
            return UINT32_MAX;
        if (*offset != (off_t)position && lseek(*fd, position, SEEK_SET) < 0)
            return UINT32_MAX;
        void *data = link_buffer(i, ptr, size);
        ssize_t count = op == 1 ? read(*fd, data, size) : write(*fd, data, size);
        if (video && (count < 0 || (op == 2 && count != size)))
            link_diagnostic("Video spool op=%u short=%d error=%d\n",op,count >= 0,count < 0 ? errno : 0);
        *offset = count < 0 ? -1 : (off_t)position + count;
        if (video && op == 2 && count > 0 && (unsigned)*offset > atomic_load(&downloaded))
            atomic_store(&downloaded,*offset);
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
