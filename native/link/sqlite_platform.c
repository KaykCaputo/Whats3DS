// The 3DS SD filesystem does not expose POSIX users or file ownership.
#include <errno.h>
#include <unistd.h>
uid_t geteuid(void) { return 1; }
int fchown(int fd, uid_t owner, gid_t group) {
    (void)fd;
    (void)owner;
    (void)group;
    errno = ENOTSUP;
    return -1;
}
