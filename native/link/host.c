#include "bridge.h"
#include "view.h"
#include <3ds.h>
#include <curl/curl.h>
#include <errno.h>
#include <malloc.h>
#include <setjmp.h>
#include <stdio.h>
#include <stdarg.h>
#include <sys/stat.h>
#include <time.h>

u32 __stacksize__ = 1 << 20;
u32 __ctru_linear_heap_size = 4 << 20;
static m4_linkInstance module;
static jmp_buf finished;
static bool instantiated;
static U32 exit_code;
static FILE *diagnostic;
static size_t diagnostic_bytes;
static char first_error[161];
static size_t first_error_len;
static bool first_error_complete;
static U32 peak_pages, reserved_pages;
static bool graphics_active;
static bool system_closing;
extern void (*__system_retAddr)(void);
_Noreturn void __real___libctru_exit(int status);

_Noreturn void __wrap___libctru_exit(int status) {
    if (!system_closing) __real___libctru_exit(status);
    // __appExit has already prepared the APT close callback. Keep the heap
    // mapped until process termination, as it still holds worker stacks.
    if (__system_retAddr) __system_retAddr();
    svcExitProcess();
}
extern u32 __ctru_heap_size;

// Keep the beginning of a fatal Go traceback, which otherwise scrolls off-screen.
static void diagnostic_write(const void *data, size_t len) {
    const size_t limit = 128 * 1024;
    if (!diagnostic || diagnostic_bytes >= limit) return;
    if (len > limit - diagnostic_bytes) len = limit - diagnostic_bytes;
    diagnostic_bytes += fwrite(data, 1, len, diagnostic);
    fflush(diagnostic);
}
void link_diagnostic(const char *format, ...) {
    char line[192];
    va_list args;
    va_start(args, format);
    int n = vsnprintf(line, sizeof line, format, args);
    va_end(args);
    if (n > 0) diagnostic_write(line, (size_t)n < sizeof line ? (size_t)n : sizeof line - 1);
}
static void link_record_stderr(const void *data, size_t len) {
    diagnostic_write(data, len);
    const char *p = data;
    for (size_t n = 0; n < len && !first_error_complete; ++n) {
        if (p[n] == '\n' || p[n] == '\r') {
            if (first_error_len) first_error_complete = true;
        } else if (first_error_len < sizeof first_error - 1) {
            first_error[first_error_len++] = p[n];
        } else first_error_complete = true;
    }
    first_error[first_error_len] = 0;
}
static _Noreturn void wasi_exit(U32 code) { exit_code = code; longjmp(finished, 1); }
void trap(Trap reason) {
    link_diagnostic("Native WASM trap: %s\n", trapDescription(reason));
    const char *message = trapDescription(reason);
    link_record_stderr(message, strlen(message));
    if (!graphics_active) printf("Runtime error: %s\n", message);
    wasi_exit(1);
}
wasmMemory *wasiMemory(wasmModuleInstance *i) {
    return m4_linkExport6_memory((m4_linkInstance *)i);
}
unsigned char *link_buffer(wasmModuleInstance *i, U32 offset, U32 length) {
    wasmMemory *mem = wasiMemory(i);
    if (offset > mem->size || length > mem->size - offset)
        trap(trapUnreachable);
    return mem->data + offset;
}
wasmMemory *link_memory(U32 pages) {
    // Reserve once: relocating the live Go heap would temporarily require two copies.
    // Try up to 40 MiB on Old 3DS, 80 MiB on New 3DS, with fallbacks.
    bool new_model = false;
    APT_CheckNew3DS(&new_model);
    const U32 candidates[] = {1280, 1024, 768, 640, 608, 576, 544, 512, 424, 400};
    link_diagnostic("Native heap=%u bytes; New3DS=%u\n", __ctru_heap_size, (unsigned)new_model);
    for (size_t n = 0; n < sizeof candidates / sizeof *candidates; ++n) {
        U32 budget = candidates[n];
        if (pages > budget || (!new_model && budget > 640)) continue;
        wasmMemory *m = calloc(1, sizeof *m);
        if (!m) break;
        m->data = calloc((size_t)budget, WASM_PAGE_SIZE);
        if (!m->data) {
            free(m);
            link_diagnostic("WASM reservation failed: %u pages\n", budget);
            continue;
        }
        // Leave native heap space for SQLite, TLS and the shared graphics UI.
        void *headroom = malloc(4 << 20);
        if (!headroom) { free(m->data); free(m); continue; }
        free(headroom);
        m->size = (U64)pages * WASM_PAGE_SIZE;
        m->pages = pages;
        m->maxPages = budget;
        // Other fields remain zero (non-shared memory), as in w2c2's allocator.
        reserved_pages = budget;
        peak_pages = pages;
        link_diagnostic("WASM initial=%u reserved=%u pages\n", pages, budget);
        return m;
    }
    link_diagnostic("WASM allocation failed: initial=%u pages\n", pages);
    trap(trapAllocationFailed);
    return NULL;
}
U32 i3_ctr9_membudget(wasmModuleInstance *i) {
    (void)i;
    return reserved_pages;
}
U32 link_grow(wasmMemory *m, U32 delta) {
    U32 old = m->pages;
    if (delta > m->maxPages - old) {
        link_diagnostic("WASM memory.grow denied: current=%u delta=%u max=%u pages\n", old, delta, m->maxPages);
        return (U32)-1;
    }
    m->pages += delta;
    m->size = (U64)m->pages * WASM_PAGE_SIZE;
    if (m->pages > peak_pages) {
        if (m->pages / 64 != peak_pages / 64) link_diagnostic("WASM peak=%u pages\n",m->pages);
        peak_pages = m->pages;
    }
    return old;
}
void link_load(wasmMemory *m) {
    FILE *f = fopen("romfs:/initial.bin", "rb");
    if (!f)
        trap(trapAllocationFailed);
    if (fseek(f, 0, SEEK_END))
        trap(trapAllocationFailed);
    long n = ftell(f);
    rewind(f);
    if (n < 0 || (U64)n > m->size || fread(m->data, 1, n, f) != (size_t)n)
        trap(trapAllocationFailed);
    fclose(f);
}
#define WASI(name) i22_wasiX5FsnapshotX5Fpreview1##name
// The Go v1.0.0 algorithm snapshot fits the console. WASI runs in ordinary,
// non-FIPS mode and takes cryptographic randomness from the console SSL
// service.
#define LINK_SESSION
static const char link_env[] = "GODEBUG=fips140=off";
static bool cancelled, workspace;
static u32 pending_keys;
static touchPosition pending_touch;
// The UI owns the HID and GPU while linked. Go only exchanges bounded
// snapshots and actions; it cannot hold a UI lock during SQL or network work.
static Thread ui_thread;
static LightLock ui_lock;
static bool ui_stop, ui_ready, ui_opened, ui_snapshot, ui_paused, ui_abandon_graphics;
static aptHookCookie ui_apt_hook;
static LinkView ui_view;
static uint8_t ui_photos[VIEW_PHOTO_SIZE];
static uint16_t *ui_viewer_pixels;
static uint32_t ui_viewer_width, ui_viewer_height;
static bool ui_viewer_pending;
static uint32_t ui_revision, ui_drawn_revision, ui_media_mask;
static uint32_t ui_action, ui_issued, ui_consumed, ui_snapshot_ack;
static char ui_composed[121];
static bool ui_exit_requested;
static uint32_t ui_loops, ui_frames, ui_gpu_busy, ui_acks;
static u64 ui_max_gap, ui_max_ack, ui_max_draw, ui_report_at, ui_wait_started;
static void scan_input(void) {
    hidScanInput();
    u32 keys=hidKeysDown(); pending_keys |= keys;
    if (keys & KEY_TOUCH) hidTouchRead(&pending_touch);
}
// Register after Citro3D so the renderer is paused before Citro3D drains
// its queue. Resume only after aptMainLoop has run every restore hook.
static void ui_suspend(APT_HookType event, void *user) {
    (void)user;
    if (event != APTHOOK_ONSUSPEND && event != APTHOOK_ONSLEEP) return;
    LightLock_Lock(&ui_lock);
    ui_paused = true;
    LightLock_Unlock(&ui_lock);
}

static void ui_worker(void *unused) {
    (void)unused;
    bool opened=link_ui_open();
    LightLock_Lock(&ui_lock); ui_ready=true; ui_opened=opened; LightLock_Unlock(&ui_lock);
    if (!opened) return;
    LinkView view;
    static uint8_t photos[VIEW_PHOTO_SIZE];
    uint32_t awaiting=0, deferred=0, revision=0;
    bool have_view=false, drag=false, dirty=false, busy=false;
    int touch_x=0,touch_y=0,drag_y=0;
    bool moved=false;
    u64 repeat_at=0, awaiting_at=0, last_loop=osGetTime();
    bool abandon_graphics = false;
    while (true) {
        bool stop, available;
        u64 now=osGetTime(), gap=now-last_loop;
        last_loop=now;
        LightLock_Lock(&ui_lock);
        ++ui_loops;
        if (gap>ui_max_gap) ui_max_gap=gap;
        stop=ui_stop; available=ui_action==0;
        abandon_graphics=ui_abandon_graphics;
        if (!stop && ui_paused) {
            LightLock_Unlock(&ui_lock);
            svcSleepThread(8000000ULL);
            continue;
        }
        bool snapshot=ui_snapshot;
        bool viewer_update=ui_viewer_pending;
        uint16_t *viewer_pixels=NULL;
        uint32_t viewer_width=0, viewer_height=0;
        if (viewer_update) {
            viewer_pixels=ui_viewer_pixels;
            viewer_width=ui_viewer_width;
            viewer_height=ui_viewer_height;
            ui_viewer_pixels=NULL;
            ui_viewer_pending=false;
        }
        if (snapshot) {
            view=ui_view; revision=ui_revision; memcpy(photos,ui_photos,sizeof photos);
            ui_snapshot=false; have_view=true;
            if (awaiting && awaiting == ui_snapshot_ack) {
                u64 latency=now-awaiting_at;
                if (latency>ui_max_ack) ui_max_ack=latency;
                ++ui_acks; awaiting=0; ui_wait_started=0;
            }
        }
        LightLock_Unlock(&ui_lock);
        if (stop) {
            free(viewer_pixels);
            break;
        }
        if (viewer_update) {
            link_ui_set_viewer(viewer_pixels,viewer_width,viewer_height);
            dirty=true;
        }
        if (snapshot) { link_ui_draw(&view,photos); dirty=true; }
        hidScanInput();
        touchPosition touch={0};
        if (hidKeysHeld() & KEY_TOUCH) hidTouchRead(&touch);
        uint32_t keys=hidKeysDown(), held=hidKeysHeld();
        uint32_t gesture=0;
        if (keys & KEY_START) {
            LightLock_Lock(&ui_lock); ui_exit_requested=true; LightLock_Unlock(&ui_lock);
            keys &= ~KEY_START;
        }
        if ((keys & KEY_TOUCH) && link_ui_scrollable(touch.py)) {
            drag=true; moved=false; touch_x=touch.px; touch_y=drag_y=touch.py;
        }
        if (drag) {
            keys &= ~KEY_TOUCH;
            if (held & KEY_TOUCH) {
                int delta=(int)touch.py-drag_y;
                if (have_view && (delta>=24 || delta<=-24)) {
                    gesture=delta<0?4096:8192;
                    drag_y=touch.py; moved=true;
                }
            } else {
                if (!moved) { keys|=KEY_TOUCH; touch.px=touch_x; touch.py=touch_y; }
                drag=false;
            }
        }
        uint32_t directions=KEY_UP|KEY_DOWN|KEY_LEFT|KEY_RIGHT;
        if (keys & directions) repeat_at=now+300;
        else if ((held & directions) && now>=repeat_at) { keys|=held&directions; repeat_at=now+100; }
        if (have_view) {
            uint32_t action=0;
            // The keyboard is local. Typing must not wait for Go to consume
            // its open notification. A close/send is queued in order.
            if (link_ui_editing() && !deferred) {
                action=link_ui_input(keys,touch.px,touch.py);
                if (action) dirty=true;
                if (action==16 || action==1024 || action==0x4000 || action==0x8000) deferred=action;
                action=0;
            } else if (available && !awaiting) {
                action=deferred;
                deferred=0;
                // Replay directions against the current text window.
                if (action==1 || action==2 || action==4 || action==8) {
                    uint32_t direction=action==1 ? KEY_UP : action==2 ? KEY_DOWN :
                                       action==4 ? KEY_LEFT : KEY_RIGHT;
                    action=link_ui_input(direction,0,0);
                }
                if (!action) action=gesture?gesture:link_ui_input(keys,touch.px,touch.py);
            } else if (!deferred && !link_ui_editing()) {
                // Coalesce at most one extra scroll intent. Never queue a
                // row-index tap against a snapshot that is about to change.
                if (gesture) deferred=gesture;
                else if (keys & directions) deferred=(keys&KEY_UP)?1:(keys&KEY_DOWN)?2:(keys&KEY_LEFT)?4:8;
            }
            if (action==2048) dirty=true;
            if (action && action!=2048) {
                LightLock_Lock(&ui_lock);
                ui_action=action;
                ++ui_issued;
                if (action==16 || action==1024 || action==0x4000) link_ui_draft(ui_composed,sizeof ui_composed);
                awaiting=(action!=512 && action!=32)?ui_issued:0;
                ui_wait_started=awaiting?now:0;
                LightLock_Unlock(&ui_lock);
                awaiting_at=now;
                dirty=true;
            }
        }
        bool next_busy=awaiting && now-awaiting_at>=150;
        if (next_busy!=busy) { busy=next_busy; link_ui_busy(busy); dirty=true; }
        if (dirty) {
            u64 started=osGetTime();
            LightLock_Lock(&ui_lock);
            bool drawn = !ui_paused && link_ui_redraw();
            u64 elapsed=osGetTime()-started;
            if (drawn) {
                ++ui_frames;
                ui_drawn_revision=revision;
                ui_media_mask=link_ui_visible_media();
            } else ++ui_gpu_busy;
            if (elapsed>ui_max_draw) ui_max_draw=elapsed;
            LightLock_Unlock(&ui_lock);
            if (drawn) dirty=false;
        }
        // Keep input polling independent of snapshots and GPU queue status.
        svcSleepThread(8000000ULL);
    }
    if (!abandon_graphics) link_ui_close();
}
// Existing SQL/TLS calls no longer need to redraw or scan HID.
void link_ui_tick(void) {}
static PrintConsole top_console, bottom_console;
static void check_application_lifecycle(void) {
    if (!aptMainLoop()) {
        // Do not wait for Go workers after the HOME Menu orders a close.
        // Native cleanup finalizes SQLite and stops graphics and transport.
        wasi_exit(0);
    }
    if (graphics_active && ui_paused) {
        LightLock_Lock(&ui_lock);
        ui_paused = false;
        LightLock_Unlock(&ui_lock);
    }
}

static void link_wait(U64 ns) {
    do {
        check_application_lifecycle();
        if (!graphics_active) scan_input();
        if (!workspace && (pending_keys & (KEY_B | KEY_START))) {
            cancelled = true;
            wasi_exit(1);
        }
        U64 step = ns > 10000000ULL ? 10000000ULL : ns;
        if (step)
            svcSleepThread(step);
        ns -= step;
    } while (ns);
}
#include "../wasi_clock_io.inc"

// Database access is provided by the SQLite imports. No guest directories are
// preopened.
U32 WASI(10_fdX5Freaddir)(wasmModuleInstance *i, U32 a, U32 b, U32 c, U64 d,
                          U32 e) {
    return WASI_ERRNO_BADF;
}
U32 WASI(15_fdX5FfilestatX5Fget)(wasmModuleInstance *i, U32 a, U32 b) {
    return WASI_ERRNO_BADF;
}
U32 WASI(17_pathX5FfilestatX5Fget)(wasmModuleInstance *i, U32 a, U32 b, U32 c,
                                   U32 d, U32 e) {
    return WASI_ERRNO_BADF;
}
U32 WASI(13_pathX5Freadlink)(wasmModuleInstance *i, U32 a, U32 b, U32 c, U32 d,
                             U32 e, U32 f) {
    return WASI_ERRNO_BADF;
}
U32 WASI(9_pathX5Fopen)(wasmModuleInstance *i, U32 a, U32 b, U32 c, U32 d,
                        U32 e, U64 f, U64 g, U32 h, U32 j) {
    return WASI_ERRNO_BADF;
}

static void present(void) {
    gfxFlushBuffers();
    gfxSwapBuffers();
    gspWaitForVBlank();
}

static void pairing_screen(const char *status, bool qr_visible) {
    consoleSelect(&top_console);
    printf("\x1b[0m\x1b[97;40m\x1b[2J\x1b[H"
           "\x1b[97;40m\x1b[3;4HWhats3DS"
           "\x1b[6;4HLink your phone"
           "\x1b[37;40m\x1b[9;4H1  Open WhatsApp on your phone."
           "\x1b[12;4H2  Select Linked devices."
           "\x1b[15;4H3  Tap Link a device."
           "\x1b[92;40m\x1b[20;4H%-43.43s"
           "\x1b[27;4HB / START  Cancel\x1b[0m",
           qr_visible ? "Scan the QR code on the touch screen." : status);
    fflush(stdout);
}

void i3_ctr7_display(wasmModuleInstance *i, U32 ptr, U32 side) {
    // The bottom screen is RGB565, just like the text console used later.
    u16 *fb = (u16 *)gfxGetFramebuffer(GFX_BOTTOM, GFX_LEFT, NULL, NULL);
    for (size_t n = 0; n < 320 * 240; ++n) fb[n] = 0x10c4;
    if (side) {
        if (side > 120) trap(trapUnreachable);
        const u8 *bits = link_buffer(i, ptr, side * side);
        int scale = 232 / side;
        int left = (320 - scale * (int)side) / 2;
        int top = (240 - scale * (int)side) / 2;
        for (int x = left-4; x < 320-left+4; ++x)
            for (int y = top-4; y < 240-top+4; ++y)
                fb[x*240 + 239-y] = 0xffff;
        for (U32 y = 0; y < side; ++y)
            for (U32 x = 0; x < side; ++x)
                if (bits[y * side + x])
                    for (int dx = 0; dx < scale; ++dx)
                        for (int dy = 0; dy < scale; ++dy)
                            fb[(left + (int)x * scale + dx) * 240 +
                               239 - top - (int)y * scale - dy] = 0;
        pairing_screen("", true);
    }
    present();
}

void i3_ctr6_status(wasmModuleInstance *i, U32 ptr, U32 len) {
    char status[97];
    if (len >= sizeof status) len = sizeof status - 1;
    memcpy(status, link_buffer(i, ptr, len), len);
    status[len] = 0;
    pairing_screen(status, false);
    link_diagnostic("Stage: %s\n", status);
    present();
}

U32 i3_ctr5_input(wasmModuleInstance *i) {
    check_application_lifecycle();
    if (graphics_active) {
        LightLock_Lock(&ui_lock);
        U32 action=ui_exit_requested?32:ui_action; ui_action=0;
        u64 now=osGetTime();
        bool report=now>=ui_report_at;
        uint32_t loops=ui_loops, frames=ui_frames, gpu_busy=ui_gpu_busy, acks=ui_acks;
        u64 gap=ui_max_gap, ack=ui_max_ack, draw=ui_max_draw, waiting=ui_wait_started?now-ui_wait_started:0;
        if (report) {
            ui_report_at=now+5000;
            ui_loops=ui_frames=ui_gpu_busy=ui_acks=0;
            ui_max_gap=ui_max_ack=ui_max_draw=0;
        }
        if (action) ui_consumed=ui_issued;
        LightLock_Unlock(&ui_lock);
        if (report) link_diagnostic("Perf UI: loops=%u frames=%u gpu_busy=%u acks=%u max_gap_ms=%llu max_ack_ms=%llu max_draw_ms=%llu pending_ms=%llu\n",loops,frames,gpu_busy,acks,(unsigned long long)gap,(unsigned long long)ack,(unsigned long long)draw,(unsigned long long)waiting);
        return action;
    }
    scan_input();
    u32 keys = pending_keys; pending_keys = 0;
    if (keys & KEY_TOUCH) {
        int x=pending_touch.px,y=pending_touch.py;
        if (y>=195) return 16;
        if (y>=65 && y<194) return 0x10000 | ((y-65)/43);
        if (y>=36 && y<59 && x>=7 && x<235) return 0x20000 | ((x-7)/76);
    }
    return ((keys&KEY_UP)?1:0)|((keys&KEY_DOWN)?2:0)|((keys&KEY_LEFT)?4:0)|
           ((keys&KEY_RIGHT)?8:0)|((keys&KEY_A)?16:0)|((keys&KEY_START)?32:0)|
           ((keys&KEY_L)?64:0)|((keys&KEY_R)?128:0)|((keys&KEY_X)?256:0);
}
void i3_ctr6_render(wasmModuleInstance *i,U32 top,U32 tn,U32 bottom,U32 bn,U32 avatar,U32 an) {
    if (tn!=sizeof(LinkView) || bottom || (an && an!=VIEW_PHOTO_SIZE)) trap(trapUnreachable);
    if (!graphics_active) {
        workspace=true;
        LightLock_Init(&ui_lock);
        ui_stop=ui_ready=ui_opened=ui_snapshot=ui_exit_requested=ui_paused=ui_abandon_graphics=false;
        ui_revision=ui_drawn_revision=ui_media_mask=0;
        ui_viewer_pixels=NULL; ui_viewer_pending=false;
        ui_action=ui_issued=ui_consumed=ui_snapshot_ack=0; ui_composed[0]=0;
        ui_loops=ui_frames=ui_gpu_busy=ui_acks=0;
        ui_max_gap=ui_max_ack=ui_max_draw=ui_wait_started=0; ui_report_at=osGetTime()+5000;
        // Same core as the guest, with slightly higher priority. No extra New
        // 3DS core or privileged scheduling is needed.
        s32 priority=0x30;
        svcGetThreadPriority(&priority,CUR_THREAD_HANDLE);
        ui_thread=threadCreate(ui_worker,NULL,64*1024,priority>0x18?priority-1:priority,0,false);
        if (ui_thread) {
            for (;;) {
                LightLock_Lock(&ui_lock); bool ready=ui_ready; graphics_active=ui_opened; LightLock_Unlock(&ui_lock);
                if (ready) break;
                svcSleepThread(1000000ULL);
            }
        }
        if (!graphics_active) {
            const char *err="Unable to initialize shared graphics UI (native RAM)";
            link_record_stderr(err,strlen(err));
            wasi_exit(1);
        }
        aptHook(&ui_apt_hook, ui_suspend, NULL);
    }
    const LinkView *view=(const LinkView *)link_buffer(i,top,tn);
    const uint8_t *photos=an?link_buffer(i,avatar,an):NULL;
    LightLock_Lock(&ui_lock);
    ui_view=*view; ui_revision=bn;
    if (photos) memcpy(ui_photos,photos,sizeof ui_photos); else memset(ui_photos,0,sizeof ui_photos);
    ui_snapshot_ack=ui_consumed; ui_snapshot=true;
    LightLock_Unlock(&ui_lock);
}
U32 i3_ctr6_viewer(wasmModuleInstance *i,U32 ptr,U32 size,U32 width,U32 height) {
    if (!graphics_active || width>VIEWER_WIDTH || height>VIEWER_HEIGHT ||
        (width==0)!=(height==0) || size!=width*height*4) return 0;
    uint16_t *pixels = NULL;
    if (size) {
        const uint8_t *src = link_buffer(i, ptr, size);
        uint32_t source_width = width, source_height = height;
        for (;;) {
            pixels = malloc(width * height * sizeof *pixels);
            if (pixels) break;
            if (width <= 48 && height <= 48) return 0;
            width = width > 1 ? width / 2 : 1;
            height = height > 1 ? height / 2 : 1;
        }
        for (uint32_t y = 0; y < height; ++y) {
            for (uint32_t x = 0; x < width; ++x) {
                uint32_t sy = y * source_height / height;
                uint32_t sx = x * source_width / width;
                const uint8_t *pixel = src + 4 * (sy * source_width + sx);
                pixels[y * width + x] = ((pixel[0] & 0xf8) << 8) |
                                       ((pixel[1] & 0xfc) << 3) | (pixel[2] >> 3);
            }
        }
    }
    LightLock_Lock(&ui_lock);
    free(ui_viewer_pixels);
    ui_viewer_pixels=pixels;
    ui_viewer_width=width;
    ui_viewer_height=height;
    ui_viewer_pending=true;
    LightLock_Unlock(&ui_lock);
    return 1;
}
U64 i3_ctr11_medialayout(wasmModuleInstance *i) {
    if (!graphics_active) return 0;
    LightLock_Lock(&ui_lock);
    U64 result=((U64)ui_drawn_revision << 32) | ui_media_mask;
    LightLock_Unlock(&ui_lock);
    return result;
}
U32 i3_ctr7_compose(wasmModuleInstance *i,U32 ptr,U32 len) {
    if (len<2 || len>513) return -1;
    char *buf=(char *)link_buffer(i,ptr,len);buf[len-1]=0;
    if (!graphics_active) return 0;
    LightLock_Lock(&ui_lock);
    size_t n=strnlen(ui_composed,len-1); memcpy(buf,ui_composed,n); buf[n]=0;
    LightLock_Unlock(&ui_lock);
    return (U32)n;
}
static bool should_relink;
void i3_ctr6_relink(wasmModuleInstance *i) { should_relink = true; }

static int link_session(void) {
    should_relink = false;
    system_closing = false;
    cancelled = false;
    workspace = false; graphics_active = false; pending_keys = 0; ui_thread=NULL; exit_code = 1;
    instantiated = false;
    memset(&module, 0, sizeof module);
    diagnostic_bytes = first_error_len = 0;
    first_error_complete = false; first_error[0] = 0;
    peak_pages = reserved_pages = 0;
    mkdir("sdmc:/3ds", 0777);
    mkdir("sdmc:/3ds/whats3ds", 0777);
    diagnostic = fopen("sdmc:/3ds/whats3ds/runtime.log", "wb");
    link_diagnostic("Whats3DS runtime diagnostic\n");
    gfxInitDefault();
    gfxSetScreenFormat(GFX_BOTTOM, GSP_RGB565_OES);
    gfxSetDoubleBuffering(GFX_BOTTOM, false);
    consoleInit(GFX_TOP, &top_console);
    pairing_screen("Connecting to WhatsApp...", false);
    i3_ctr7_display(NULL, 0, 0);
    void *soc = memalign(4096, 1 << 20);
    const Result soc_result = soc ? socInit(soc, 1 << 20) : -1;
    const Result ssl_result = sslcInit(0);
    const Result rom_result = romfsInit();
    const CURLcode curl_result = curl_global_init(CURL_GLOBAL_DEFAULT);
    bool sockets = R_SUCCEEDED(soc_result);
    bool entropy = R_SUCCEEDED(ssl_result);
    bool rom = R_SUCCEEDED(rom_result);
    bool curl = curl_result == CURLE_OK;
    link_diagnostic("Console init: soc=0x%08x ssl=0x%08x romfs=0x%08x curl=%d\n",
                    (unsigned)soc_result, (unsigned)ssl_result, (unsigned)rom_result,
                    (int)curl_result);
    if (sockets && entropy && rom && curl) {
        if (!setjmp(finished)) {
            m4_linkInstantiate(&module, NULL);
            instantiated = true;
            m4_linkExport6_X5Fstart(&module);
            exit_code = 0;
        }
        if (instantiated)
            m4_linkFreeInstance(&module);
    } else {
        const char *message = "Console services unavailable.";
        link_record_stderr(message, strlen(message));
    }
    system_closing = aptShouldClose();
    if (ui_thread) {
        if (graphics_active) aptUnhook(&ui_apt_hook);
        LightLock_Lock(&ui_lock);
        ui_abandon_graphics = system_closing;
        ui_stop = true;
        LightLock_Unlock(&ui_lock);
        const u64 timeout = system_closing ? 1000000000ULL : UINT64_MAX;
        if (threadJoin(ui_thread, timeout) == 0) {
            threadFree(ui_thread);
            ui_thread = NULL;
            free(ui_viewer_pixels);
            ui_viewer_pixels = NULL;
            graphics_active = false;
        }
    }
    link_shutdown_db();
    bool tls_stopped = link_shutdown_tls(system_closing);
    if (curl && tls_stopped)
        curl_global_cleanup();
    if (rom)
        romfsExit();
    if (entropy)
        sslcExit();
    if (tls_stopped) {
        if (sockets) socExit();
        free(soc);
    }
    const char *update_result = link_update_finish(!system_closing && workspace && exit_code == 0);
    link_diagnostic("Exit=%u peak=%u reserved=%u pages\n", exit_code, peak_pages, reserved_pages);
    bool log_saved = diagnostic != NULL;
    if (diagnostic) { fclose(diagnostic); diagnostic = NULL; }
    if (system_closing) return 0;
    if (workspace && exit_code == 0 && !update_result) { gfxExit(); return 0; }
    if (workspace) {
        gfxSetDoubleBuffering(GFX_TOP,false); gfxSetDoubleBuffering(GFX_BOTTOM,false);
        consoleInit(GFX_BOTTOM,&bottom_console); consoleInit(GFX_TOP,&top_console);
    }
    consoleSelect(&top_console);
    if (workspace) consoleClear();
    else i3_ctr7_display(NULL, 0, 0);
    if (update_result) printf("Whats3DS update\n\n%s\n", update_result);
    if (cancelled) printf("\nLink cancelled.\n");
    if (first_error_len) printf("\x1b[0m\x1b[2J\x1b[HWhats3DS | Runtime error\n\n%s\n", first_error);
    if (log_saved) printf("\nDetails: /3ds/whats3ds/runtime.log\n");
    printf("\nPress START to exit.\n");
    fflush(stdout);
    gfxFlushBuffers();
    gfxSwapBuffers();
    while (aptMainLoop()) {
        hidScanInput();
        if (hidKeysDown() & KEY_START)
            break;
        gspWaitForVBlank();
    }
    system_closing = aptShouldClose();
    if (!system_closing) gfxExit();
    return 0;
}

int link_mode(const char *launch_path) {
    link_update_init(launch_path);
    int result;
    do { result = link_session(); } while (should_relink && !system_closing && aptMainLoop());
    system_closing = system_closing || aptShouldClose();
    return result;
}
