// libjpeg-turbo 3.1 uses this jmemsys backing-store ABI. The devkitPro
// build supplies jmemnobs, whose default open routine always raises an error.
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>
#include <errno.h>
#include <fcntl.h>
#include <jpeglib.h>
#include <jerror.h>
#include "bridge.h"

struct backing_store_struct;
typedef struct backing_store_struct *Store;
struct backing_store_struct {
    void (*read)(j_common_ptr, Store, void *, long, long);
    void (*write)(j_common_ptr, Store, void *, long, long);
    void (*close)(j_common_ptr, Store);
    FILE *file;
    char path[64];
};

static void read_rows(j_common_ptr jpeg, Store store, void *buf, long pos, long size) {
    if (fseek(store->file, pos, SEEK_SET) || fread(buf, 1, size, store->file) != (size_t)size)
        ERREXIT(jpeg, JERR_TFILE_READ);
}

static void write_rows(j_common_ptr jpeg, Store store, void *buf, long pos, long size) {
    if (fseek(store->file, pos, SEEK_SET) || fwrite(buf, 1, size, store->file) != (size_t)size)
        ERREXIT(jpeg, JERR_TFILE_WRITE);
}

static void close_store(j_common_ptr jpeg, Store store) {
    (void)jpeg;
    fclose(store->file);
    unlink(store->path);
}

void __wrap_jpeg_open_backing_store(j_common_ptr jpeg, Store store, long bytes) {
    if (bytes <= 0 || bytes > 32L * 1024 * 1024) ERREXIT(jpeg, JERR_NO_BACKING_STORE);
    static unsigned sequence;
    snprintf(store->path, sizeof store->path, "sdmc:/3ds/whats3ds/jpeg-%u.tmp", sequence++ % 8);
    int fd = open(store->path, O_CREAT | O_TRUNC | O_RDWR, 0600);
    if (fd < 0) {
        link_diagnostic("JPEG scratch open: errno=%d\n", errno);
        ERREXIT(jpeg, JERR_NO_BACKING_STORE);
    }
    store->file = fdopen(fd, "w+b");
    if (!store->file) {
        close(fd);
        unlink(store->path);
        ERREXIT(jpeg, JERR_NO_BACKING_STORE);
    }
    store->read = read_rows;
    store->write = write_rows;
    store->close = close_store;
}
