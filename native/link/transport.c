#include "bridge.h"
#include <curl/curl.h>
#include <string.h>
#include <stdio.h>
#include <ctype.h>

extern const char whatsapp_media_roots[];
static CURL *connections[5];
static CURLM *dialers[5];
static bool ready[5];

U32 i3_ctr4_dial(wasmModuleInstance *i, U32 ptr, U32 len) {
    char host[254], url[270];
    if (!len || len >= sizeof(host)) return -1;
    memcpy(host, link_buffer(i, ptr, len), len); host[len] = 0;
    for (U32 n=0;n<len;n++) if (!(isalnum((unsigned char)host[n]) || host[n]=='.' || host[n]=='-')) return -1;
    const char *domains[]={"whatsapp.com","whatsapp.net","fbcdn.net"};
    bool allowed=false;
    for (unsigned n=0;n<3;n++) {size_t d=strlen(domains[n]);if (len>=d && !strcmp(host+len-d,domains[n]) && (len==d || host[len-d-1]=='.')) allowed=true;}
    if (!allowed) return -1;
    snprintf(url,sizeof(url),"https://%s:443/",host);
    for (U32 id = 1; id < 5; ++id) {
        if (connections[id])
            continue;
        CURL *s = curl_easy_init();
        if (!s)
            return -1;
        struct curl_blob ca = {(void *)whatsapp_media_roots,
                               strlen(whatsapp_media_roots), CURL_BLOB_NOCOPY};
        if (curl_easy_setopt(s, CURLOPT_URL,
                             url) ||
            curl_easy_setopt(s, CURLOPT_CAINFO_BLOB, &ca) ||
            curl_easy_setopt(s, CURLOPT_PROXY, "") ||
            curl_easy_setopt(s, CURLOPT_SSL_VERIFYPEER, 1L) ||
            curl_easy_setopt(s, CURLOPT_SSL_VERIFYHOST, 2L) ||
            curl_easy_setopt(s, CURLOPT_CONNECTTIMEOUT, 15L) ||
            curl_easy_setopt(s, CURLOPT_HTTP_VERSION,
                             (long)CURL_HTTP_VERSION_1_1) ||
            curl_easy_setopt(s, CURLOPT_CONNECT_ONLY, 1L)) {
            link_diagnostic("TLS setup failed\n");
            curl_easy_cleanup(s);
            return -1;
        }
        CURLM *multi=curl_multi_init();
        if (!multi || curl_multi_add_handle(multi,s)!=CURLM_OK) {
            if (multi) curl_multi_cleanup(multi);
            curl_easy_cleanup(s); return -1;
        }
        connections[id]=s; dialers[id]=multi; ready[id]=false;
        return id;
    }
    return -1;
}
// Poll connect-only TLS without blocking the entire Go runtime on each dial.
// Keep the easy handle attached after completion, as required by libcurl.
U32 i3_ctr8_dialpoll(wasmModuleInstance *i,U32 id) {
    link_ui_tick();
    if (!id || id>=5 || !connections[id] || !dialers[id]) return -1;
    if (ready[id]) return 1;
    int running=0;
    CURLMcode rc=curl_multi_perform(dialers[id],&running);
    if (rc!=CURLM_OK) {link_diagnostic("TLS multi failed: %d\n",(int)rc);return -1;}
    int pending=0; CURLMsg *msg;
    while ((msg=curl_multi_info_read(dialers[id],&pending))) {
        if (msg->msg!=CURLMSG_DONE) continue;
        if (msg->data.result!=CURLE_OK) {link_diagnostic("TLS connect failed: curl=%d\n",(int)msg->data.result);return -1;}
        ready[id]=true;link_diagnostic("TLS connected: slot=%u\n",id);return 1;
    }
    return running ? 0 : -1;
}
static U32 transfer(wasmModuleInstance *i, U32 id, U32 ptr, U32 len,
                    bool write) {
    link_ui_tick();
    if (!id || id >= 5 || !connections[id] || !ready[id])
        return -1;
    // Keep each TLS write below the embedded TLS record limit. Go's Write
    // loops over partial writes, so the WebSocket frame remains intact.
    if (write && len > 4096) len = 4096;
    void *b = link_buffer(i, ptr, len);
    size_t count = 0;
    CURLcode rc = write ? curl_easy_send(connections[id], b, len, &count)
                        : curl_easy_recv(connections[id], b, len, &count);
    if (rc == CURLE_AGAIN)
        return -2;
    if (rc != CURLE_OK) {
        link_diagnostic("TLS %s failed: slot=%u curl=%d\n", write ? "write" : "read", id, (int)rc);
        return -1;
    }
    if (!count && len) link_diagnostic("TLS %s returned zero: slot=%u\n", write ? "write" : "read", id);
    return count;
}
U32 i3_ctr7_readtls(wasmModuleInstance *i, U32 id, U32 ptr, U32 len) {
    return transfer(i, id, ptr, len, false);
}
U32 i3_ctr8_writetls(wasmModuleInstance *i, U32 id, U32 ptr, U32 len) {
    return transfer(i, id, ptr, len, true);
}
void i3_ctr6_hangup(wasmModuleInstance *i, U32 id) {
    if (id && id < 5 && connections[id]) {
        if (dialers[id]) curl_multi_remove_handle(dialers[id],connections[id]);
        curl_easy_cleanup(connections[id]);
        if (dialers[id]) curl_multi_cleanup(dialers[id]);
        connections[id] = NULL; dialers[id]=NULL; ready[id]=false;
    }
}
void link_shutdown_tls(void) {
    for (U32 id = 1; id < 5; ++id)
        i3_ctr6_hangup(NULL, id);
}
