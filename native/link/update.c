#include "bridge.h"
#include <3ds.h>
#include <stdio.h>
#include <string.h>
#include <strings.h>
#include <sys/stat.h>
#include <unistd.h>

#define TITLE_ID UINT64_C(0x000400000F37D200)
#define CIA_PATH "/3ds/whats3ds/update.cia"
static const char partial[] = "sdmc:/3ds/whats3ds/update.part";
static const char cia[] = "sdmc:" CIA_PATH;
static char executable[512];
static U32 package_kind;
static FILE *download;
static bool verified;

void link_update_init(const char *path) {
    u64 id;
    if (R_SUCCEEDED(APT_GetProgramID(&id)) && id == TITLE_ID) {
        package_kind = 2;
        return;
    }
    if (!path) return;
    if (!strncmp(path, "sdmc:", 5)) path += 5;
    size_t len = strlen(path);
    if (len < 6 || len + 10 >= sizeof executable || path[0] != '/' ||
        strcasecmp(path + len - 5, ".3dsx")) return;
    snprintf(executable, sizeof executable, "sdmc:%s", path);
    if (access(executable, F_OK) == 0) package_kind = 1;
}

U32 i3_ctr10_updatemode(wasmModuleInstance *i) {
    (void)i;
    return package_kind;
}

U32 i3_ctr10_updateopen(wasmModuleInstance *i) {
    (void)i;
    if (!package_kind || download || verified) return 0;
    download = fopen(partial, "wb");
    return download != NULL;
}

U32 i3_ctr11_updatewrite(wasmModuleInstance *i, U32 offset, U32 length) {
    if (!download || !length || length > 32768) return 0;
    return fwrite(link_buffer(i, offset, length), 1, length, download) == length;
}

U32 i3_ctr11_updateclose(wasmModuleInstance *i, U32 accept) {
    (void)i;
    if (!download) return 0;
    bool flushed = fflush(download) == 0 && fsync(fileno(download)) == 0;
    bool closed = fclose(download) == 0;
    download = NULL;
    verified = accept && flushed && closed;
    if (!verified) unlink(partial);
    return verified;
}

void i3_ctr13_updatediscard(wasmModuleInstance *i) {
    if (download) i3_ctr11_updateclose(i, 0);
    if (verified) {
        verified = false;
        unlink(partial);
    }
}

static bool install_cia(void) {
    unlink(cia);
    if (rename(partial, cia) != 0) return false;
    if (R_FAILED(amInit())) return false;
    Handle input;
    Result rc = FSUSER_OpenFileDirectly(&input, ARCHIVE_SDMC, fsMakePath(PATH_EMPTY, ""),
                                        fsMakePath(PATH_ASCII, CIA_PATH), FS_OPEN_READ, 0);
    bool ok = false;
    if (R_SUCCEEDED(rc)) {
        AM_TitleInfo info;
        rc = AM_GetCiaFileInfo(MEDIATYPE_SD, &info, input);
        if (R_SUCCEEDED(rc) && info.titleID == TITLE_ID) {
            Handle output;
            rc = AM_StartCiaInstall(MEDIATYPE_SD, &output);
            if (R_SUCCEEDED(rc)) {
                unsigned char buf[16 << 10];
                u64 offset = 0, size = 0;
                rc = FSFILE_GetSize(input, &size);
                while (R_SUCCEEDED(rc) && offset < size) {
                    u32 read = 0, written = 0;
                    rc = FSFILE_Read(input, &read, offset, buf, sizeof buf);
                    if (R_FAILED(rc) || !read) break;
                    rc = FSFILE_Write(output, &written, offset, buf, read, FS_WRITE_FLUSH);
                    if (R_FAILED(rc) || written != read) break;
                    offset += written;
                }
                if (R_SUCCEEDED(rc) && size > 0 && offset == size) {
                    rc = AM_FinishCiaInstall(output);
                    ok = R_SUCCEEDED(rc);
                }
                if (!ok) AM_CancelCIAInstall(output);
            }
        }
        FSFILE_Close(input);
    }
    amExit();
    if (ok) unlink(cia);
    else link_diagnostic("CIA update install failed: 0x%08lx\n", (unsigned long)rc);
    return ok;
}

static bool install_3dsx(void) {
    char backup[sizeof executable + 5];
    snprintf(backup, sizeof backup, "%s.bak", executable);
    if (access(backup, F_OK) == 0 || rename(executable, backup) != 0) return false;
    if (rename(partial, executable) == 0) {
        unlink(backup);
        return true;
    }
    if (rename(backup, executable) != 0)
        link_diagnostic("3DSX update: previous executable is in the .bak file\n");
    return false;
}

const char *link_update_finish(bool apply) {
    if (download) i3_ctr11_updateclose(NULL, 0);
    if (!verified) return NULL;
    verified = false;
    if (!apply) {
        unlink(partial);
        return NULL;
    }
    if (package_kind == 2) {
        if (install_cia()) return "Update installed. Reopen Whats3DS.";
        if (access(cia, F_OK) == 0)
            return "Install /3ds/whats3ds/update.cia with FBI.";
        return "Could not prepare the update on the SD card.";
    }
    if (install_3dsx()) return "Update installed. Reopen Whats3DS.";
    return "Could not replace the 3DSX. Check the SD card.";
}
