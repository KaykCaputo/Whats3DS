// The 3DS SD filesystem does not expose POSIX users or file ownership.
#include "sqlite_platform.h"
#include "sqlite3-binding.h"
#include <errno.h>
#include <sys/stat.h>
#include <unistd.h>

uid_t geteuid(void) { return 1; }
int fchown(int fd, uid_t owner, gid_t group) {
    (void)fd;
    (void)owner;
    (void)group;
    errno = ENOTSUP;
    return -1;
}

// SQLite probes the database header even when the file has just been created.
// Turn a failed SD read at EOF into the short read SQLite expects, and retry
// only the bytes that actually exist when a request crosses EOF.
static ssize_t sd_read(int fd, void *buffer, size_t size) {
    ssize_t count = read(fd, buffer, size);
    if (count >= 0 || errno == EINTR)
        return count;

    const int read_errno = errno;
    const off_t offset = lseek(fd, 0, SEEK_CUR);
    struct stat info;
    if (offset >= 0 && fstat(fd, &info) == 0 && S_ISREG(info.st_mode)) {
        if (offset >= info.st_size)
            return 0;
        const off_t remaining = info.st_size - offset;
        if (remaining < (off_t)size)
            return read(fd, buffer, (size_t)remaining);
    }
    errno = read_errno;
    return -1;
}

int link_sqlite_platform_init(void) {
    sqlite3_vfs *vfs = sqlite3_vfs_find("unix-dotfile");
    if (!vfs || vfs->iVersion < 3 || !vfs->xSetSystemCall)
        return SQLITE_NOTFOUND;
    return vfs->xSetSystemCall(vfs, "read", (sqlite3_syscall_ptr)sd_read);
}
