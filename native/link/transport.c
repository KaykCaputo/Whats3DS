#include "bridge.h"
#include <3ds.h>
#include <curl/curl.h>
#include <fcntl.h>
#include <stdatomic.h>
#include <string.h>
#include <stdio.h>
#include <ctype.h>

extern const char whatsapp_media_roots[];
enum { TLS_SLOTS = 5, TLS_CHUNK = 4096 };
enum { IO_IDLE, IO_PENDING, IO_DONE };

typedef struct {
    atomic_int state;
    size_t length, count, offset;
    CURLcode result;
    unsigned char data[TLS_CHUNK];
} Transfer;

typedef struct {
    CURL *connection;
    Thread thread;
    atomic_int state;
    atomic_bool cancelled, finished;
    CURLcode result;
    char error[CURL_ERROR_SIZE];
    Transfer read, write;
} Dial;

static Dial dialers[TLS_SLOTS];

static int dial_progress(void *arg, curl_off_t a, curl_off_t b,
                         curl_off_t c, curl_off_t d) {
    (void)a; (void)b; (void)c; (void)d;
    return atomic_load(&((Dial *)arg)->cancelled);
}

static bool perform_transfer(Dial *dial, Transfer *io, bool write) {
    if (atomic_load(&io->state) != IO_PENDING) return false;
    io->count = 0;
    io->result = write ? curl_easy_send(dial->connection, io->data, io->length, &io->count)
                       : curl_easy_recv(dial->connection, io->data, io->length, &io->count);
    if (io->result == CURLE_AGAIN) return false;
    atomic_store(&io->state, IO_DONE);
    return true;
}

static void dial_worker(void *arg) {
    Dial *dial = arg;
    CURL *connection = dial->connection;
    dial->result = curl_easy_perform(connection);
    if (dial->result == CURLE_OK) {
        curl_socket_t socket = CURL_SOCKET_BAD;
        CURLcode result = curl_easy_getinfo(connection, CURLINFO_ACTIVESOCKET, &socket);
        int flags = socket == CURL_SOCKET_BAD ? -1 : fcntl(socket, F_GETFL, 0);
        if (result != CURLE_OK || flags < 0 ||
            fcntl(socket, F_SETFL, flags | O_NONBLOCK) < 0) {
            dial->result = CURLE_COULDNT_CONNECT;
            snprintf(dial->error, sizeof dial->error, "Could not enable nonblocking socket I/O");
        }
    }
    if (dial->result != CURLE_OK) {
        curl_easy_cleanup(connection);
        atomic_store(&dial->state, -1);
        atomic_store(&dial->finished, true);
        return;
    }
    atomic_store(&dial->state, 1);
    // One thread owns each easy handle. Never lend a WASM pointer to it.
    while (!atomic_load(&dial->cancelled)) {
        bool worked = perform_transfer(dial, &dial->write, true);
        if (atomic_load(&dial->cancelled)) break;
        worked = perform_transfer(dial, &dial->read, false) || worked;
        if (!worked) svcSleepThread(2000000ULL);
    }
    curl_easy_cleanup(connection);
    atomic_store(&dial->finished, true);
}

static bool reap_connection(Dial *dial, u64 timeout) {
    if (threadJoin(dial->thread, timeout) != 0) return false;
    threadFree(dial->thread);
    dial->thread = NULL;
    dial->connection = NULL;
    memset(dial->read.data, 0, sizeof dial->read.data);
    memset(dial->write.data, 0, sizeof dial->write.data);
    return true;
}

U32 i3_ctr4_dial(wasmModuleInstance *i, U32 ptr, U32 len) {
    char host[254], url[270];
    if (!len || len >= sizeof(host)) return -1;
    memcpy(host, link_buffer(i, ptr, len), len); host[len] = 0;
    for (U32 n=0;n<len;n++) if (!(isalnum((unsigned char)host[n]) || host[n]=='.' || host[n]=='-')) return -1;
    const char *domains[]={"whatsapp.com","whatsapp.net","fbcdn.net"};
    bool allowed=!strcmp(host,"api.github.com") || !strcmp(host,"github.com") ||
        !strcmp(host,"release-assets.githubusercontent.com") || !strcmp(host,"objects.githubusercontent.com");
    for (unsigned n=0;n<3;n++) {size_t d=strlen(domains[n]);if (len>=d && !strcmp(host+len-d,domains[n]) && (len==d || host[len-d-1]=='.')) allowed=true;}
    if (!allowed) return -1;
    snprintf(url,sizeof(url),"https://%s:443/",host);
    for (U32 id = 1; id < TLS_SLOTS; ++id) {
        Dial *dial = &dialers[id];
        if (dial->thread && atomic_load(&dial->cancelled) &&
            atomic_load(&dial->finished))
            reap_connection(dial, UINT64_MAX);
        if (dial->thread)
            continue;
        CURL *s = curl_easy_init();
        if (!s)
            return -1;
        struct curl_blob ca = {(void *)whatsapp_media_roots,
                               strlen(whatsapp_media_roots), CURL_BLOB_NOCOPY};
        dial->error[0] = 0;
        if (curl_easy_setopt(s, CURLOPT_ERRORBUFFER, dial->error) ||
            curl_easy_setopt(s, CURLOPT_URL,
                             url) ||
            curl_easy_setopt(s, CURLOPT_CAINFO_BLOB, &ca) ||
            curl_easy_setopt(s, CURLOPT_PROXY, "") ||
            curl_easy_setopt(s, CURLOPT_SSL_VERIFYPEER, 1L) ||
            curl_easy_setopt(s, CURLOPT_SSL_VERIFYHOST, 2L) ||
            curl_easy_setopt(s, CURLOPT_NOSIGNAL, 1L) ||
            curl_easy_setopt(s, CURLOPT_CONNECTTIMEOUT, 15L) ||
            curl_easy_setopt(s, CURLOPT_TIMEOUT, 20L) ||
            curl_easy_setopt(s, CURLOPT_NOPROGRESS, 0L) ||
            curl_easy_setopt(s, CURLOPT_XFERINFOFUNCTION, dial_progress) ||
            curl_easy_setopt(s, CURLOPT_XFERINFODATA, dial) ||
            curl_easy_setopt(s, CURLOPT_HTTP_VERSION,
                             (long)CURL_HTTP_VERSION_1_1) ||
            curl_easy_setopt(s, CURLOPT_CONNECT_ONLY, 1L)) {
            link_diagnostic("TLS setup failed\n");
            curl_easy_cleanup(s);
            return -1;
        }
        // DNS resolution can block inside libcurl on the 3DS. Run the
        // handshake off the Go thread so APT and the inbox can keep polling.
        atomic_store(&dial->state, 0);
        atomic_store(&dial->cancelled, false);
        atomic_store(&dial->finished, false);
        atomic_store(&dial->read.state, IO_IDLE);
        atomic_store(&dial->write.state, IO_IDLE);
        dial->connection = s;
        s32 priority = 0x30;
        svcGetThreadPriority(&priority, CUR_THREAD_HANDLE);
        dial->thread = threadCreate(dial_worker, dial, 64 * 1024, priority, 0, false);
        if (!dial->thread) {
            curl_easy_cleanup(s);
            dial->connection = NULL;
            return -1;
        }
        return id;
    }
    return -1;
}

U32 i3_ctr8_dialpoll(wasmModuleInstance *i, U32 id) {
    if (!id || id >= TLS_SLOTS || !dialers[id].thread) return -1;
    Dial *dial = &dialers[id];
    if (atomic_load(&dial->cancelled)) return -1;
    int state = atomic_load(&dial->state);
    if (state < 0)
        link_diagnostic("TLS connect failed: curl=%d (%s)\n", (int)dial->result,
                        dial->error[0] ? dial->error : curl_easy_strerror(dial->result));
    else if (state > 0)
        link_diagnostic("TLS connected: slot=%u\n", id);
    return state < 0 ? -(int)dial->result : state;
}

static U32 transfer(wasmModuleInstance *i, U32 id, U32 ptr, U32 len,
                    bool write) {
    if (!id || id >= TLS_SLOTS || !dialers[id].thread) return -1;
    Dial *dial = &dialers[id];
    if (atomic_load(&dial->cancelled) || atomic_load(&dial->state) != 1) return -1;
    if (!len) return 0;
    if (len > TLS_CHUNK) len = TLS_CHUNK;
    Transfer *io = write ? &dial->write : &dial->read;
    switch (atomic_load(&io->state)) {
    case IO_IDLE:
        io->length = write ? len : TLS_CHUNK;
        io->offset = 0;
        if (write) memcpy(io->data, link_buffer(i, ptr, len), len);
        atomic_store(&io->state, IO_PENDING);
        return -2;
    case IO_PENDING:
        return -2;
    case IO_DONE:
        break;
    default:
        return -1;
    }
    if (io->result != CURLE_OK) {
        CURLcode rc = io->result;
        atomic_store(&io->state, IO_IDLE);
        link_diagnostic("TLS %s failed: slot=%u curl=%d\n", write ? "write" : "read", id, (int)rc);
        return -1;
    }
    size_t count = io->count - io->offset;
    if (write && count > len) return -1;
    if (count > len) count = len;
    if (!write && count) memcpy(link_buffer(i, ptr, count), io->data + io->offset, count);
    io->offset += count;
    if (io->offset == io->count) {
        io->offset = 0;
        atomic_store(&io->state, !write && count ? IO_PENDING : IO_IDLE);
    }
    if (!count) link_diagnostic("TLS %s returned zero: slot=%u\n", write ? "write" : "read", id);
    return count;
}

U32 i3_ctr7_readtls(wasmModuleInstance *i, U32 id, U32 ptr, U32 len) {
    return transfer(i, id, ptr, len, false);
}
U32 i3_ctr8_writetls(wasmModuleInstance *i, U32 id, U32 ptr, U32 len) {
    return transfer(i, id, ptr, len, true);
}
void i3_ctr6_hangup(wasmModuleInstance *i, U32 id) {
    if (!id || id >= TLS_SLOTS || !dialers[id].thread) return;
    Dial *dial = &dialers[id];
    atomic_store(&dial->cancelled, true);
    if (atomic_load(&dial->finished)) reap_connection(dial, UINT64_MAX);
}
bool link_shutdown_tls(bool system_close) {
    const u64 deadline = osGetTime() + 1000;
    bool all_stopped = true;
    for (U32 id = 1; id < TLS_SLOTS; ++id)
        if (dialers[id].thread) atomic_store(&dialers[id].cancelled, true);
    for (U32 id = 1; id < TLS_SLOTS; ++id) {
        if (!dialers[id].thread) continue;
        // A stalled SOC call may ignore curl's cancellation. Let APT
        // complete the process exit and reclaim the socket in that case.
        const u64 now = osGetTime();
        const u64 wait = !system_close ? UINT64_MAX :
            now >= deadline ? 0 : (deadline - now) * 1000000ULL;
        if (!reap_connection(&dialers[id], wait)) all_stopped = false;
    }
    return all_stopped;
}
