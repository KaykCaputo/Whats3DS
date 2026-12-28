#include "bridge.h"
#include "sqlite3-binding.h"
#include "sqlite_platform.h"
#include <sys/stat.h>
#include <errno.h>
#include <unistd.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

// The 3DS application is the sole owner of this database and uses one Go SQL
// connection.
static sqlite3 *db;
static bool checked_stale_lock;
static U64 inbox_revision;
static bool inbox_dirty;

// The inbox reads these three protocol tables directly. Signal keys and
// session writes do not change anything on either screen.
static void track_inbox_write(void *ctx, int op, const char *schema,
                              const char *table, sqlite3_int64 row) {
    if (!strncmp(table, "ui_", 3) || !strcmp(table, "whatsmeow_lid_map") ||
        !strcmp(table, "whatsmeow_contacts") || !strcmp(table, "whatsmeow_chat_settings"))
        inbox_dirty = true;
}

static int commit_inbox_writes(void *ctx) {
    if (inbox_dirty)
        ++inbox_revision;
    inbox_dirty = false;
    return 0;
}

static void discard_inbox_writes(void *ctx) {
    inbox_dirty = false;
}

static sqlite3_stmt *statements[16];

enum { IDLE_STATEMENTS = 12, IDLE_STATEMENT_BYTES = 256 << 10 };
static struct {
    sqlite3_stmt *stmt;
    int bytes;
    U32 used;
} idle[IDLE_STATEMENTS];
static U32 idle_clock;
static int idle_bytes;

static void drop_idle(unsigned n) {
    sqlite3_finalize(idle[n].stmt);
    idle_bytes -= idle[n].bytes;
    idle[n].stmt = NULL;
    idle[n].bytes = 0;
}

static bool flush_idle(void) {
    bool dropped = false;
    for (unsigned n = 0; n < IDLE_STATEMENTS; ++n) {
        if (!idle[n].stmt) continue;
        drop_idle(n);
        dropped = true;
    }
    return dropped;
}

static sqlite3_stmt *take_idle(const char *q, U32 size) {
    for (unsigned n = 0; n < IDLE_STATEMENTS; ++n) {
        if (!idle[n].stmt) continue;
        const char *sql = sqlite3_sql(idle[n].stmt);
        if (!sql || strlen(sql) != size || memcmp(sql, q, size)) continue;
        sqlite3_stmt *stmt = idle[n].stmt;
        idle_bytes -= idle[n].bytes;
        idle[n].stmt = NULL;
        idle[n].bytes = 0;
        return stmt;
    }
    return NULL;
}

static bool repeats(const char *sql) {
    static const char *const verbs[] = {"SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "BEGIN", "COMMIT"};
    while (*sql == ' ' || *sql == '\n' || *sql == '\t') ++sql;
    for (unsigned n = 0; n < sizeof verbs / sizeof *verbs; ++n)
        if (!sqlite3_strnicmp(sql, verbs[n], strlen(verbs[n]))) return true;
    return false;
}

static int retire(sqlite3_stmt *stmt) {
    const int rc = sqlite3_reset(stmt);
    const char *sql = sqlite3_sql(stmt);
    const int bytes = sqlite3_stmt_status(stmt, SQLITE_STMTSTATUS_MEMUSED, 0);
    if (rc != SQLITE_OK || !sql || !repeats(sql) || bytes > IDLE_STATEMENT_BYTES / 2) {
        sqlite3_finalize(stmt);
        return rc;
    }
    sqlite3_clear_bindings(stmt);
    for (;;) {
        unsigned slot = IDLE_STATEMENTS, oldest = IDLE_STATEMENTS;
        for (unsigned n = 0; n < IDLE_STATEMENTS; ++n) {
            if (!idle[n].stmt) slot = n;
            else if (oldest == IDLE_STATEMENTS || idle[n].used < idle[oldest].used) oldest = n;
        }
        if (slot < IDLE_STATEMENTS && idle_bytes + bytes <= IDLE_STATEMENT_BYTES) {
            idle[slot].stmt = stmt;
            idle[slot].bytes = bytes;
            idle[slot].used = ++idle_clock;
            idle_bytes += bytes;
            return rc;
        }
        drop_idle(oldest);
    }
}

enum { CACHE_PAGES = 200 };

bool link_reserve_sqlite(void) {
    static void *heap;
    const int capacity = 2 << 20;
    if (heap)
        return true;
    void *arena = malloc(capacity);
    if (!arena)
        return false;
    int header = 0;
    int rc = sqlite3_config(SQLITE_CONFIG_PCACHE_HDRSZ, &header);
    const int page = (4096 + header + 7) & ~7;
    const int pages = CACHE_PAGES * page;
    if (pages >= capacity) { free(arena); return false; }
    if (rc == SQLITE_OK)
        rc = sqlite3_config(SQLITE_CONFIG_PAGECACHE, arena, page, CACHE_PAGES);
    // Sorters spill to the SD before filling the reserved heap with runs.
    if (rc == SQLITE_OK)
        rc = sqlite3_config(SQLITE_CONFIG_PMASZ, 8u);
    if (rc == SQLITE_OK)
        rc = sqlite3_config(SQLITE_CONFIG_HEAP, (char *)arena + pages, capacity - pages, 32);
    if (rc != SQLITE_OK) {
        link_diagnostic("SQLite heap configuration failed: code=%d\n", rc);
        free(arena);
        return false;
    }
    heap = arena;
    link_diagnostic("SQLite reserved=%d bytes\n", capacity);
    return true;
}

static void log_storage_error(const char *operation, int rc) {
    switch (rc & 0xff) {
    case SQLITE_NOMEM:
    case SQLITE_IOERR:
    case SQLITE_CANTOPEN:
    case SQLITE_READONLY:
    case SQLITE_FULL:
    case SQLITE_CORRUPT:
    case SQLITE_NOTADB:
        link_diagnostic("SQLite %s: code=%d (%s), OS error=0x%08x\n",
                        operation, rc, sqlite3_errstr(rc),
                        db ? (unsigned)sqlite3_system_errno(db) : 0);
        if ((rc & 0xff) == SQLITE_NOMEM) {
            sqlite3_int64 used, peak;
            sqlite3_status64(SQLITE_STATUS_MEMORY_USED, &used, &peak, 0);
            link_diagnostic("SQLite heap: used=%lld peak=%lld bytes\n", used, peak);
            flush_idle();
            if (db) sqlite3_db_release_memory(db);
        }
        break;
    }
}

static bool session_directory(const char *path) {
    if (mkdir(path, 0700) == 0)
        return true;
    const int error = errno;
    struct stat info;
    if (error == EEXIST && stat(path, &info) == 0 && S_ISDIR(info.st_mode))
        return true;
    link_diagnostic("SQLite cannot create %s: OS error=0x%08x\n", path, (unsigned)error);
    return false;
}

static sqlite3_stmt *statement(U32 id) {
    if (!id || id >= sizeof(statements) / sizeof(*statements) ||
        !statements[id])
        trap(trapUnreachable);
    return statements[id];
}
U32 i3_ctr6_dbopen(wasmModuleInstance *i) {
    if (db)
        return SQLITE_BUSY;
    if (!session_directory("sdmc:/3ds") ||
        !session_directory("sdmc:/3ds/whats3ds") ||
        !session_directory("sdmc:/3ds/whats3ds/session") ||
        setenv("SQLITE_TMPDIR", "/3ds/whats3ds/session", 1) != 0)
        return SQLITE_CANTOPEN;
    int rc = link_sqlite_platform_init();
    if (rc != SQLITE_OK) {
        link_diagnostic("SQLite could not initialize the SD adapter: code=%d\n", rc);
        return rc;
    }
    // One foreground 3DS app owns the session. The Azahar launcher also
    // serializes instances of this profile. Only remove an empty stale lock;
    // preserve the database and rollback journal for SQLite's own recovery.
    if (!checked_stale_lock) {
        if (rmdir("sdmc:/3ds/whats3ds/session/device.sqlite.lock") == 0) {
            link_diagnostic("Recovered stale SQLite lock\n");
        } else if (errno != ENOENT) {
            link_diagnostic("SQLite lock recovery failed: errno=%d\n", errno);
            return SQLITE_BUSY;
        }
        checked_stale_lock = true;
    }
    rc = sqlite3_open_v2("/3ds/whats3ds/session/device.sqlite", &db,
                         SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE | SQLITE_OPEN_EXRESCODE,
                         "unix-dotfile");
    // Keep the SD lock and reuse the rollback journal between transactions.
    // This database has one owner, and FULL sync preserves crash recovery.
    if (rc == SQLITE_OK)
        rc = sqlite3_exec(db,
                          "PRAGMA foreign_keys=ON; PRAGMA synchronous=FULL;"
                          "PRAGMA locking_mode=EXCLUSIVE; PRAGMA cache_size=192;",
                          NULL, NULL, NULL);
    if (rc == SQLITE_OK) {
        inbox_dirty = false;
        ++inbox_revision;
        sqlite3_update_hook(db, track_inbox_write, NULL);
        sqlite3_commit_hook(db, commit_inbox_writes, NULL);
        sqlite3_rollback_hook(db, discard_inbox_writes, NULL);
    } else {
        log_storage_error("open", rc);
        sqlite3_close(db);
        db = NULL;
    }
    return rc;
}
U32 i3_ctr7_dbclose(wasmModuleInstance *i) {
    flush_idle();
    int rc = sqlite3_close(db);
    if (rc == SQLITE_OK)
        db = NULL;
    return rc;
}
void link_shutdown_db(void) {
    for (size_t i = 1; i < sizeof(statements) / sizeof(*statements); ++i) {
        sqlite3_finalize(statements[i]);
        statements[i] = NULL;
    }
    flush_idle();
    sqlite3_close(db);
    db = NULL;
}
U32 i3_ctr7_prepare(wasmModuleInstance *i, U32 ptr, U32 size, U32 used) {
    const char *q = (char *)link_buffer(i, ptr, size), *end = q;
    unsigned char *result = link_buffer(i, used, 4);
    if (!db || size > INT32_MAX)
        return -SQLITE_MISUSE;
    for (U32 id = 1; id < sizeof(statements) / sizeof(*statements); ++id) {
        if (statements[id])
            continue;
        statements[id] = take_idle(q, size);
        if (statements[id]) {
            memcpy(result, &size, 4);
            return id;
        }
        int rc = sqlite3_prepare_v2(db, q, (int)size, &statements[id], &end);
        if ((rc & 0xff) == SQLITE_NOMEM && flush_idle())
            rc = sqlite3_prepare_v2(db, q, (int)size, &statements[id], &end);
        if (rc != SQLITE_OK) {
            log_storage_error("prepare", rc);
            return -rc;
        }
        uint32_t consumed = end - q;
        memcpy(result, &consumed, 4);
        return statements[id] ? id : 0;
    }
    return -SQLITE_BUSY;
}
U32 i3_ctr8_finalize(wasmModuleInstance *i, U32 id) {
    int rc = retire(statement(id));
    statements[id] = NULL;
    return rc;
}
U32 i3_ctr4_bind(wasmModuleInstance *i, U32 id, U32 index, U32 kind, U64 num,
                 U32 ptr, U32 len) {
    sqlite3_stmt *s = statement(id);
    static const char empty = 0;
    const void *p = len ? (const void *)link_buffer(i, ptr, len) : (const void *)&empty;
    switch (kind) {
    case SQLITE_NULL:
        return sqlite3_bind_null(s, index);
    case SQLITE_INTEGER:
        return sqlite3_bind_int64(s, index, num);
    case SQLITE_TEXT:
        return sqlite3_bind_text(s, index, p, len, SQLITE_TRANSIENT);
    case SQLITE_BLOB:
        return sqlite3_bind_blob(s, index, p, len, SQLITE_TRANSIENT);
    default:
        return SQLITE_MISMATCH;
    }
}
U32 i3_ctr4_step(wasmModuleInstance *i, U32 id) {
    link_ui_tick();
    const int rc = sqlite3_step(statement(id));
    log_storage_error("step", rc);
    return rc;
}
U32 i3_ctr7_columns(wasmModuleInstance *i, U32 id) {
    return sqlite3_column_count(statement(id));
}
U32 i3_ctr7_coltype(wasmModuleInstance *i, U32 id, U32 col) {
    return sqlite3_column_type(statement(id), col);
}
U64 i3_ctr6_colint(wasmModuleInstance *i, U32 id, U32 col) {
    return sqlite3_column_int64(statement(id), col);
}
U32 i3_ctr8_colbytes(wasmModuleInstance *i, U32 id, U32 col, U32 kind, U32 ptr,
                     U32 cap) {
    sqlite3_stmt *s = statement(id);
    const void *src;
    int n;
    if (kind == 0) {
        src = sqlite3_column_name(s, col);
        if (!src)
            return -1;
        n = strlen(src);
    } else {
        src = kind == SQLITE_BLOB ? sqlite3_column_blob(s, col)
                                  : sqlite3_column_text(s, col);
        n = sqlite3_column_bytes(s, col);
    }
    if (cap) {
        if ((U32)n != cap || !src)
            return -1;
        memcpy(link_buffer(i, ptr, cap), src, cap);
    }
    return n;
}
U32 i3_ctr7_changes(wasmModuleInstance *i) { return sqlite3_changes(db); }
U64 i3_ctr8_inboxrev(wasmModuleInstance *i) {
    return inbox_revision;
}
U64 i3_ctr6_lastid(wasmModuleInstance *i) {
    return sqlite3_last_insert_rowid(db);
}
