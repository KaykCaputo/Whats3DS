#include <unistd.h>
#include "bridge.h"
#include "video_file.h"
#include "video.h"
#include "view.h"
#include "language.h"
#include "lid.h"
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
static LightLock diagnostic_lock;
static size_t diagnostic_bytes;
static char first_error[161];
static size_t first_error_len;
static bool first_error_complete;
static U32 initial_pages, peak_pages, reserved_pages;
static bool graphics_active;
static bool system_closing;
static void *soc_buffer;
static bool soc_ready;
extern void (*__system_retAddr)(void);

static _Noreturn void finish_home_close(void) {
    // APT prepares its close callback here. Keep the process services and
    // mapped worker stacks valid until the kernel reclaims them.
    aptExit();
    if (__system_retAddr) __system_retAddr();
    svcExitProcess();
}
extern u32 __ctru_heap_size;

// Keep the beginning of a fatal Go traceback, which otherwise scrolls off-screen.
static void diagnostic_write(const void *data, size_t len) {
    const size_t limit = 128 * 1024;
    LightLock_Lock(&diagnostic_lock);
    if (diagnostic && diagnostic_bytes < limit) {
        if (len > limit - diagnostic_bytes) len = limit - diagnostic_bytes;
        diagnostic_bytes += fwrite(data, 1, len, diagnostic);
        fflush(diagnostic);
    }
    LightLock_Unlock(&diagnostic_lock);
}

static bool close_diagnostic(void) {
    LightLock_Lock(&diagnostic_lock);
    bool saved = diagnostic != NULL;
    if (diagnostic) {
        fclose(diagnostic);
        diagnostic = NULL;
    }
    LightLock_Unlock(&diagnostic_lock);
    return saved;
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
    if (!graphics_active) printf("%s: %s\n", console_tr("Runtime error"), message);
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
    const U32 candidates[] = {1280, 1024, 768, 640, 608, 576, 544, 512, 480, 448, 432, 424, 416, 408, 400, 396, 392, 388, 384, 380, 376, 372, 368, 364, 360};
    link_diagnostic("Native heap=%u bytes; New3DS=%u\n", __ctru_heap_size, (unsigned)new_model);
    // Keep a contiguous block for TLS and media while choosing the WASM
    // limit. A volatile pointer keeps the compiler from eliding the probe.
    void *volatile headroom = malloc(1664 * 1024);
    if (!headroom) trap(trapAllocationFailed);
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
        free(headroom);
        m->size = (U64)pages * WASM_PAGE_SIZE;
        m->pages = pages;
        m->maxPages = budget;
        // Other fields remain zero (non-shared memory), as in w2c2's allocator.
        reserved_pages = budget;
        initial_pages = peak_pages = pages;
        link_diagnostic("WASM initial=%u reserved=%u pages\n", pages, budget);
        return m;
    }
    free(headroom);
    link_diagnostic("WASM allocation failed: initial=%u pages\n", pages);
    trap(trapAllocationFailed);
    return NULL;
}
U32 i3_ctr9_membudget(wasmModuleInstance *i) {
    (void)i;
    return initial_pages << 16 | reserved_pages;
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
// Shrinking stacks during GC needs a second stack span before freeing the first.
// The fixed WASM heap cannot always provide that span during app-state replay.
static const char link_env[] = "GODEBUG=fips140=off,gcshrinkstackoff=1";
static bool cancelled, workspace;
static u32 pending_keys;
static touchPosition pending_touch;
// The UI owns the HID and GPU while linked. Go only exchanges bounded
// snapshots and actions; it cannot hold a UI lock during SQL or network work.
static Thread ui_thread;
static LightLock ui_lock;
static LightEvent ui_start_event;
static bool transport_resumed;
static bool ui_stop, ui_snapshot, ui_paused, ui_resumed, ui_photos_changed;
static bool ui_keyboard_pending;
static uint32_t ui_keyboard_result;
static aptHookCookie ui_apt_hook;
static LinkView ui_view;
static uint8_t ui_photos[VIEW_PHOTO_SIZE];
static uint16_t *ui_viewer_pixels;
static uint32_t ui_viewer_width, ui_viewer_height;
static bool ui_viewer_pending;
static uint16_t ui_camera_frame[320 * 240];
static uint32_t ui_camera_width, ui_camera_height;
static bool ui_camera_pending;
static uint32_t ui_revision, ui_drawn_revision, ui_media_mask;
static uint32_t ui_action, ui_issued, ui_consumed, ui_snapshot_ack;
static char ui_composed[VIEW_DRAFT];
static bool ui_exit_requested;
static uint32_t ui_loops, ui_frames, ui_gpu_busy, ui_acks;
static u64 ui_max_gap, ui_max_ack, ui_max_draw, ui_report_at, ui_wait_started;
void link_submit_camera_frame(const uint16_t *pixels, unsigned width, unsigned height) {
    if (!graphics_active) return;
    LightLock_Lock(&ui_lock);
    ui_camera_pending = pixels != NULL;
    if (pixels) {
        memcpy(ui_camera_frame, pixels, (size_t)width * height * sizeof *pixels);
        ui_camera_width = width;
        ui_camera_height = height;
    }
    LightLock_Unlock(&ui_lock);
}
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
    lid_suspend();
    LightLock_Lock(&ui_lock);
    link_video_pause();
    ui_paused = true;
    LightLock_Unlock(&ui_lock);
}

static void ui_worker(void *unused) {
    (void)unused;
    LightEvent_Wait(&ui_start_event);
    LinkView view;
    static uint8_t photos[VIEW_PHOTO_SIZE];
    uint32_t awaiting=0, deferred=0, revision=0;
    int scroll=0, drag_start=0;
    u64 drag_at=0, delete_at=0;
    bool audio_pending=false;
    bool have_view=false, drag=false, dirty=false, busy=false;
    int touch_x=0,touch_y=0,drag_y=0;
    bool moved=false;
    unsigned video_kib = 0;
    u64 refresh_at=0, slide_at=0;
    int slider=0, slide_x=0;
    u64 repeat_at=0, awaiting_at=0, last_loop=osGetTime();
    while (true) {
        bool stop, available;
        u64 now=osGetTime(), gap=now-last_loop;
        last_loop=now;
        LightLock_Lock(&ui_lock);
        ++ui_loops;
        if (gap>ui_max_gap) ui_max_gap=gap;
        stop=ui_stop; available=ui_action==0;
        const bool dark = lid_is_closed();
        if (!stop && (ui_paused || ui_keyboard_pending || dark)) {
            if (dark) ui_resumed = true;
            LightLock_Unlock(&ui_lock);
            svcSleepThread(dark ? 50000000ULL : 8000000ULL);
            continue;
        }
        bool keyboard_closed = ui_keyboard_result != 0;
        if (keyboard_closed) {
            deferred = ui_keyboard_result;
            ui_keyboard_result = 0;
            dirty = true;
        }
        const bool resumed = ui_resumed;
        ui_resumed = false;
        bool snapshot=ui_snapshot, photos_changed=false;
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
            view=ui_view; revision=ui_revision;
            photos_changed=ui_photos_changed;
            if (photos_changed) memcpy(photos,ui_photos,sizeof photos);
            ui_snapshot=ui_photos_changed=false; have_view=true;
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
        if (snapshot) { link_ui_draw(&view,photos_changed ? photos : NULL); dirty=true; }
        // Another app or the system keyboard may have used the screens.
        if (resumed || keyboard_closed) { link_ui_invalidate(); dirty=true; }
        hidScanInput();
        touchPosition touch={0};
        if (hidKeysHeld() & KEY_TOUCH) hidTouchRead(&touch);
        uint32_t keys=hidKeysDown(), held=hidKeysHeld();
        // A confirm/cancel press belongs to the applet, not to the chat.
        if (keyboard_closed) keys = held = 0;
        if (keys & KEY_START) {
            LightLock_Lock(&ui_lock); ui_exit_requested=true; LightLock_Unlock(&ui_lock);
            keys &= ~KEY_START;
        }
        if (!have_view || !view.video_state || !(held & KEY_TOUCH)) slider=0;
        else if (keys & KEY_TOUCH) {
            slider = touch.py>=28 && touch.py<66 ? 42 :
                touch.py>=130 && touch.py<169 && touch.px>=44 && touch.px<192 ? 149 : 0;
            slide_x=touch.px;
            slide_at=now+100;
        } else if (slider && now>=slide_at && abs((int)touch.px-slide_x)>=3) {
            keys |= KEY_TOUCH;
            touch.py=slider;
            if (slider==149) touch.px=touch.px<54 ? 54 : touch.px>170 ? 170 : touch.px;
            slide_x=touch.px;
            slide_at=now+100;
        }
        if ((keys & KEY_TOUCH) && link_ui_scrollable(touch.py)) {
            drag=true; moved=false; touch_x=touch.px; touch_y=drag_y=drag_start=touch.py;
            drag_at=now;
        }
        if (drag) {
            keys &= ~KEY_TOUCH;
            if (held & KEY_TOUCH) {
                const int rows=(drag_y-(int)touch.py)/(CHAT_ROW_HEIGHT*3/4);
                if (have_view && rows) {
                    scroll+=rows;
                    drag_y-=rows*(CHAT_ROW_HEIGHT*3/4); moved=true;
                }
            } else {
                if (!moved) { keys|=KEY_TOUCH; touch.px=touch_x; touch.py=touch_y; }
                else if (now-drag_at<220) scroll+=drag_y<drag_start ? 4 : -4;
                drag=false;
            }
        }
        uint32_t directions=KEY_UP|KEY_DOWN|KEY_LEFT|KEY_RIGHT;
        if (keys & directions) repeat_at=now+300;
        else if ((held & directions) && now>=repeat_at) { keys|=held&directions; repeat_at=now+100; }
        const uint32_t pad=KEY_CPAD_UP|KEY_CPAD_DOWN|KEY_CPAD_LEFT|KEY_CPAD_RIGHT;
        if (link_ui_list_open()) {
            if ((keys & KEY_DRIGHT) && (held & KEY_L)) keys |= KEY_L;
            if (keys & KEY_CPAD_DOWN) ++scroll;
            if (keys & KEY_CPAD_UP) --scroll;
            keys &= ~pad;
        } else scroll=0;
        if (!(held & KEY_TOUCH) && link_ui_release()) dirty=true;
        if (keys & KEY_TOUCH) delete_at=now+400;
        else if ((held & KEY_TOUCH) && now>=delete_at && link_ui_deleting(touch.px,touch.py)) {
            keys|=KEY_X; delete_at=now+60;
        }
        if (have_view) {
            uint32_t action=0;
            // Keep one press while the guest is preparing the next snapshot.
            if (link_ui_audio_shortcut()) {
                if (keys & KEY_R) audio_pending=true;
                keys &= ~KEY_R;
            } else {
                audio_pending=false;
            }
            // The keyboard is local. Typing must not wait for Go to consume
            // its open notification. A close/send is queued in order.
            if (link_ui_editing() && !deferred) {
                action=link_ui_input(keys,touch.px,touch.py);
                if (action) dirty=true;
                if (action==16 || action==1024 || action==0x4000 || action==SEARCH_MESSAGES || action==(ATTACH_ACTION|11) || action==0x8000) deferred=action;
                action=0;
            } else if (available && !awaiting) {
                action=deferred;
                deferred=0;
                if (!action && audio_pending) {
                    action=link_ui_input(KEY_R,0,0);
                    audio_pending=false;
                }
                // Replay directions against the current text window.
                if (action==1 || action==2 || action==4 || action==8) {
                    uint32_t direction=action==1 ? KEY_UP : action==2 ? KEY_DOWN :
                                       action==4 ? KEY_LEFT : KEY_RIGHT;
                    action=link_ui_input(direction,0,0);
                }
                if (!action && scroll) {
                    const int rows=scroll>100 ? 100 : scroll<-100 ? -100 : scroll;
                    action=SCROLL_CHATS|(uint32_t)(rows+128);
                    scroll=0;
                }
                if (!action) action=link_ui_input(keys,touch.px,touch.py);
            } else if (!deferred && !link_ui_editing()) {
                // Coalesce at most one extra scroll intent. Never queue a
                // row-index tap against a snapshot that is about to change.
                if ((keys & directions) && !(keys & KEY_DRIGHT)) deferred=(keys&KEY_UP)?1:(keys&KEY_DOWN)?2:(keys&KEY_LEFT)?4:8;
            }
            if (action==2048) dirty=true;
            if (action && action!=2048) {
                LightLock_Lock(&ui_lock);
                const bool opening = action == 512 || action == REPLY_ACTION;
                bool launch_keyboard = opening && link_ui_use_system_keyboard();
                ui_keyboard_pending = launch_keyboard;
                // Bind a reply to the snapshot the user saw before opening the keyboard.
                ui_action=action==REPLY_ACTION ? REPLY_ACTION|revision : action;
                ++ui_issued;
                if (action==16 || action==1024 || action==0x4000 || action==SEARCH_MESSAGES || action==(ATTACH_ACTION|11)) link_ui_draft(ui_composed,sizeof ui_composed);
                awaiting=(!opening && action!=32)?ui_issued:0;
                ui_wait_started=awaiting?now:0;
                LightLock_Unlock(&ui_lock);
                if (launch_keyboard) continue;
                awaiting_at=now;
                dirty=true;
            }
        }
        bool next_busy=awaiting && now-awaiting_at>=150;
        if (next_busy!=busy) { busy=next_busy; link_ui_busy(busy); dirty=true; }
        LightLock_Lock(&ui_lock);
        if (ui_camera_pending && !ui_paused) {
            link_ui_set_camera_frame(ui_camera_frame, ui_camera_width, ui_camera_height);
            ui_camera_pending = false;
            dirty = true;
        }
        if (have_view && view.video_state && view.video_state<=VIDEO_PAUSED && now>=refresh_at) {
            refresh_at=now+160;
            link_ui_invalidate();
            dirty=true;
        }
        if (have_view && view.video_state == VIDEO_LOADING && video_kib != link_video_bytes()/1024) {
            video_kib = link_video_bytes()/1024;
            link_ui_invalidate();
            dirty = true;
        }
        if (dirty) {
            u64 started=osGetTime();
            bool drawn = !ui_paused && link_ui_redraw();
            u64 elapsed=osGetTime()-started;
            if (drawn) {
                ++ui_frames;
                ui_drawn_revision=revision;
                ui_media_mask=link_ui_visible_media();
            } else ++ui_gpu_busy;
            if (elapsed>ui_max_draw) ui_max_draw=elapsed;
            if (drawn) dirty=false;
        }
        LightLock_Unlock(&ui_lock);
        // Keep input polling independent of snapshots and GPU queue status.
        svcSleepThread(8000000ULL);
    }
}

static bool reserve_ui_worker(void) {
    if (!link_ui_prepare())
        return false;
    LightLock_Init(&ui_lock);
    LightEvent_Init(&ui_start_event, RESET_ONESHOT);
    transport_resumed=ui_stop=ui_snapshot=ui_exit_requested=ui_paused=ui_resumed=false;
    memset(ui_photos,0,sizeof ui_photos);
    ui_photos_changed=true;
    ui_keyboard_pending=false;
    ui_keyboard_result=0;
    ui_revision=ui_drawn_revision=ui_media_mask=0;
    ui_viewer_pixels=NULL; ui_viewer_pending=false; ui_camera_pending=false;
    ui_action=ui_issued=ui_consumed=ui_snapshot_ack=0; ui_composed[0]=0;
    ui_loops=ui_frames=ui_gpu_busy=ui_acks=0;
    ui_max_gap=ui_max_ack=ui_max_draw=ui_wait_started=0;
    // Reserve the stack now. The worker sleeps until the inbox has a frame.
    s32 priority=0x30;
    svcGetThreadPriority(&priority,CUR_THREAD_HANDLE);
    ui_thread=threadCreate(ui_worker,NULL,64*1024,priority>0x18?priority-1:priority,0,false);
    if (!ui_thread) {
        link_diagnostic("Graphics: could not create the UI thread\n");
        link_ui_close();
        return false;
    }
    return true;
}
// Existing SQL/TLS calls no longer need to redraw or scan HID.
void link_ui_tick(void) {}
static PrintConsole top_console, bottom_console;
enum {
    UPDATE_LEAVE, UPDATE_CHECKING, UPDATE_OFFER, UPDATE_DOWNLOADING,
    UPDATE_FAILED, UPDATE_INSTALLING
};
static U32 startup_update_stage;
static void check_application_lifecycle(void) {
    if (!aptMainLoop()) {
        // Do not wait for Go workers after the HOME Menu orders a close.
        // Native cleanup finalizes SQLite and stops graphics and transport.
        wasi_exit(0);
    }
    if (graphics_active) lid_poll();
    if (graphics_active && ui_paused) {
        LightLock_Lock(&ui_lock);
        transport_resumed = true;
        ui_paused = false;
        ui_resumed = true;
        LightLock_Unlock(&ui_lock);
    }
}

static void link_wait(U64 ns) {
    do {
        check_application_lifecycle();
        if (!graphics_active) scan_input();
        if (!workspace && ((pending_keys & KEY_START) ||
                           (!startup_update_stage && (pending_keys & KEY_B)))) {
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
U32 WASI(21_pathX5FremoveX5Fdirectory)(wasmModuleInstance *i, U32 fd, U32 path, U32 size) {
    return WASI_ERRNO_BADF;
}
U32 WASI(16_pathX5FunlinkX5Ffile)(wasmModuleInstance *i, U32 fd, U32 path, U32 size) {
    return WASI_ERRNO_BADF;
}

// Guest media uses an app-owned SD handle, never a WASI file descriptor.
U32 WASI(20_fdX5FfilestatX5FsetX5Fsize)(wasmModuleInstance *i, U32 fd, U64 size) {
    return WASI_ERRNO_BADF;
}
U32 WASI(8_fdX5Fpread)(wasmModuleInstance *i, U32 fd, U32 vec, U32 count, U64 offset, U32 result) {
    return WASI_ERRNO_BADF;
}
U32 WASI(9_fdX5Fpwrite)(wasmModuleInstance *i, U32 fd, U32 vec, U32 count, U64 offset, U32 result) {
    return WASI_ERRNO_BADF;
}
U32 WASI(7_fdX5Fseek)(wasmModuleInstance *i, U32 fd, U64 offset, U32 whence, U32 result) {
    return WASI_ERRNO_BADF;
}

static void present(void) {
    gfxFlushBuffers();
    gfxSwapBuffers();
    gspWaitForVBlank();
}

static void loading_screen(const char *status) {
    consoleSelect(&top_console);
    printf("\x1b[0m\x1b[2J\x1b[3;4HWhats3DS\x1b[12;4H%.43s\x1b[27;4H%s", console_tr(status), console_tr("START  Exit"));
    fflush(stdout);
}

static void pairing_screen(void) {
    consoleSelect(&top_console);
    printf("\x1b[0m\x1b[97;40m\x1b[2J\x1b[H"
           "\x1b[97;40m\x1b[3;4HWhats3DS"
           "\x1b[6;4H%s\x1b[37;40m\x1b[9;4H%s\x1b[12;4H%s\x1b[15;4H%s"
           "\x1b[92;40m\x1b[20;4H%-43.43s\x1b[27;4H%s\x1b[0m",
           console_tr("Link your phone"), console_tr("1  Open WhatsApp on your phone."),
           console_tr("2  Select Linked devices."), console_tr("3  Tap Link a device."),
           console_tr("Scan the QR code on the touch screen."), console_tr("B / START  Cancel"));
    fflush(stdout);
}

U32 i3_ctr12_resetnetwork(wasmModuleInstance *i) {
    (void)i;
    // A libcurl worker can still own a socket after the HTTP caller exits.
    if (!link_shutdown_tls(0)) return 0;
    if (soc_ready) {
        const Result closed = socExit();
        link_diagnostic("Update socket service closed: result=0x%08x\n", (unsigned)closed);
    }
    const Result result = socInit(soc_buffer, 1 << 20);
    soc_ready = R_SUCCEEDED(result);
    link_diagnostic("WhatsApp socket service opened: result=0x%08x\n", (unsigned)result);
    return soc_ready ? 1 : (U32)-1;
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
        pairing_screen();
        link_diagnostic("Pairing QR displayed\n");
    }
    present();
}

void i3_ctr6_status(wasmModuleInstance *i, U32 ptr, U32 len) {
    char status[97];
    if (len >= sizeof status) len = sizeof status - 1;
    memcpy(status, link_buffer(i, ptr, len), len);
    status[len] = 0;
    loading_screen(status);
    link_diagnostic("Stage: %s\n", status);
    present();
}

void i3_ctr12_updatescreen(wasmModuleInstance *i, U32 stage, U32 ptr, U32 len) {
    pending_keys = 0;
    if (stage == UPDATE_LEAVE) {
        startup_update_stage = stage;
        i3_ctr7_display(NULL, 0, 0);
        return;
    }
    if (!startup_update_stage) consoleInit(GFX_BOTTOM, &bottom_console);
    startup_update_stage = stage;
    const char *heading = "";
    switch (stage) {
    case UPDATE_CHECKING: heading = "Checking GitHub for updates..."; break;
    case UPDATE_OFFER: heading = "Update available"; break;
    case UPDATE_DOWNLOADING: heading = "Downloading update..."; break;
    case UPDATE_FAILED: heading = "Could not download the update"; break;
    case UPDATE_INSTALLING: heading = "Installing update..."; break;
    }
    char detail[49];
    if (len >= sizeof detail) len = sizeof detail - 1;
    if (len) memcpy(detail, link_buffer(i, ptr, len), len);
    detail[len] = 0;
    consoleSelect(&top_console);
    printf("\x1b[0m\x1b[2J\x1b[3;4HWhats3DS\x1b[9;4H%s\x1b[12;4H%s", console_tr(heading), detail);

    consoleSelect(&bottom_console);
    printf("\x1b[0m\x1b[2J");
    if (stage == UPDATE_OFFER || stage == UPDATE_FAILED) {
        const char *accept = stage == UPDATE_OFFER ? "A  Update" : "A  Retry";
        for (int row = 23; row <= 27; ++row) {
            printf("\x1b[%d;4H\x1b[30m\x1b[48;2;111;222;173m %-13s "
                   "\x1b[%d;23H\x1b[97m\x1b[48;2;29;45;55m %-13s \x1b[0m",
                   row, row == 25 ? console_tr(accept) : "", row, row == 25 ? console_tr("B  Skip") : "");
        }
    } else if (stage == UPDATE_DOWNLOADING) {
        printf("\x1b[25;23H\x1b[97m\x1b[48;2;29;45;55m %-13s \x1b[0m", console_tr("B  Cancel"));
    }
    link_diagnostic("Startup update: %s%s%s\n", heading, len ? " " : "", detail);
    fflush(stdout);
    present();
}

U32 i3_ctr12_updatechoice(wasmModuleInstance *i) {
    (void)i;
    check_application_lifecycle();
    scan_input();
    u32 keys = pending_keys;
    pending_keys = 0;
    if (keys & KEY_START) {
        cancelled = true;
        wasi_exit(1);
    }
    if (keys & KEY_B) return 2;
    bool offer = startup_update_stage == UPDATE_OFFER || startup_update_stage == UPDATE_FAILED;
    if (offer && (keys & KEY_A)) return 1;
    if ((keys & KEY_TOUCH) && pending_touch.py >= 176 && pending_touch.py < 216) {
        if (offer && pending_touch.px >= 24 && pending_touch.px < 144) return 1;
        if (pending_touch.px >= 176 && pending_touch.px < 296) return 2;
    }
    return 0;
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
        bool launch_keyboard = (action == 512 || (action & REPLY_ACTION)) && ui_keyboard_pending;
        LightLock_Unlock(&ui_lock);
        if (launch_keyboard) {
            // Launch on the APT thread. The worker yields ownership of the
            // editor until return. Suspend hooks must be free to take ui_lock.
            uint32_t result = link_ui_run_system_keyboard();
            LightLock_Lock(&ui_lock);
            ui_keyboard_result = result;
            ui_keyboard_pending = false;
            LightLock_Unlock(&ui_lock);
        }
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
        link_ui_start();
        ui_report_at=osGetTime()+5000;
        aptHook(&ui_apt_hook, ui_suspend, NULL);
        graphics_active=true;
        lid_start();
        LightEvent_Signal(&ui_start_event);
    }
    const LinkView *view=(const LinkView *)link_buffer(i,top,tn);
    const uint8_t *photos=an?link_buffer(i,avatar,an):NULL;
    LightLock_Lock(&ui_lock);
    ui_view=*view; ui_revision=bn;
    if (photos) { memcpy(ui_photos,photos,sizeof ui_photos); ui_photos_changed=true; }
    ui_snapshot_ack=ui_consumed; ui_snapshot=true;
    LightLock_Unlock(&ui_lock);
}
void link_submit_viewer(uint16_t *pixels, U32 width, U32 height) {
    LightLock_Lock(&ui_lock);
    free(ui_viewer_pixels);
    ui_viewer_pixels=pixels;
    ui_viewer_width=width;
    ui_viewer_height=height;
    ui_viewer_pending=true;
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
    link_submit_viewer(pixels, width, height);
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
U32 i3_ctr9_lidclosed(wasmModuleInstance *i) {
    (void)i;
    U32 state = lid_is_closed() | (transport_resumed ? 2u : 0u);
    transport_resumed = false;
    return state;
}
U32 i3_ctr11_notifyflags(wasmModuleInstance *i) {
    (void)i;
    return lid_notify_flags();
}
U32 i3_ctr6_notify(wasmModuleInstance *i, U32 ptr, U32 len, U32 chat, U32 unread, U32 text, U32 size) {
    return lid_notify((const char *)link_buffer(i, ptr, len), len, chat, unread,
                      (const char *)link_buffer(i, text, size), size);
}
static bool should_relink;
void i3_ctr6_relink(wasmModuleInstance *i) { should_relink = true; }

static int link_session(void) {
    should_relink = false;
    system_closing = false;
    cancelled = false;
    workspace = false; graphics_active = false; pending_keys = 0; ui_thread=NULL; exit_code = 1;
    startup_update_stage = UPDATE_LEAVE;
    instantiated = false;
    memset(&module, 0, sizeof module);
    diagnostic_bytes = first_error_len = 0;
    first_error_complete = false; first_error[0] = 0;
    initial_pages = peak_pages = reserved_pages = 0;
    mkdir("sdmc:/3ds", 0777);
    mkdir("sdmc:/3ds/whats3ds", 0777);
    language_load();
    lid_load();
    osSetSpeedupEnable(true);
    unlink(VIDEO_PATH);
    unlink(VIDEO_PART);
    unlink("sdmc:/3ds/whats3ds/media.tmp");
    unlink("sdmc:/3ds/whats3ds/history.tmp");
    unlink("sdmc:/3ds/whats3ds/recording.tmp");
    diagnostic = fopen("sdmc:/3ds/whats3ds/runtime.log", "wb");
    link_diagnostic("Whats3DS runtime diagnostic\n");
    u64 program_id = 0;
    if (R_SUCCEEDED(APT_GetProgramID(&program_id)))
        link_diagnostic("Program ID=%016llX\n", (unsigned long long)program_id);
    gfxInitDefault();
    gfxSetScreenFormat(GFX_BOTTOM, GSP_RGB565_OES);
    gfxSetDoubleBuffering(GFX_BOTTOM, false);
    consoleInit(GFX_TOP, &top_console);
    loading_screen("Preparing the app...");
    i3_ctr7_display(NULL, 0, 0);
    soc_buffer = memalign(4096, 1 << 20);
    const Result soc_result = soc_buffer ? socInit(soc_buffer, 1 << 20) : -1;
    link_reserve_microphone();
    const Result ssl_result = sslcInit(0);
    const Result rom_result = romfsInit();
    const CURLcode curl_result = curl_global_init(CURL_GLOBAL_DEFAULT);
    const bool storage = link_reserve_sqlite();
    soc_ready = R_SUCCEEDED(soc_result);
    bool entropy = R_SUCCEEDED(ssl_result);
    bool rom = R_SUCCEEDED(rom_result);
    bool curl = curl_result == CURLE_OK;
    link_diagnostic("Console init: soc=0x%08x ssl=0x%08x romfs=0x%08x curl=%d\n",
                    (unsigned)soc_result, (unsigned)ssl_result, (unsigned)rom_result,
                    (int)curl_result);
    const bool services = soc_ready && entropy && rom && curl;
    const bool graphics = services && storage && reserve_ui_worker();
    if (graphics) {
        link_diagnostic("Graphics reserved before WASM: linear free=%zu bytes\n", linearSpaceFree());
        if (!setjmp(finished)) {
            m4_linkInstantiate(&module, NULL);
            instantiated = true;
            m4_linkExport6_X5Fstart(&module);
            exit_code = 0;
        }
        if (instantiated)
            m4_linkFreeInstance(&module);
    } else {
        const char *message = "Could not initialize graphics.";
        if (!services) message = "Console services unavailable.";
        else if (!storage) message = "Not enough memory for conversation storage.";
        link_record_stderr(message, strlen(message));
    }
    link_video_stop();
    system_closing = aptShouldClose();
    lid_stop();
    if (ui_thread) {
        if (graphics_active) aptUnhook(&ui_apt_hook);
        LightLock_Lock(&ui_lock);
        ui_stop = true;
        LightLock_Unlock(&ui_lock);
        LightEvent_Signal(&ui_start_event);
        const u64 timeout = system_closing ? 1000000000ULL : UINT64_MAX;
        if (threadJoin(ui_thread, timeout) == 0) {
            threadFree(ui_thread);
            ui_thread = NULL;
            free(ui_viewer_pixels);
            ui_viewer_pixels = NULL;
            graphics_active = false;
            if (!system_closing) link_ui_close();
        }
    }
    if (!system_closing) {
        link_clear_attachment();
        link_release_microphone();
    }
    link_discard_video();
    link_shutdown_db();
    bool tls_stopped = link_shutdown_tls(system_closing ? 1000000000ULL : UINT64_MAX);
    if (system_closing) {
        link_diagnostic("HOME Menu close: graphics stopped=%u, TLS stopped=%u\n", ui_thread == NULL, tls_stopped);
        close_diagnostic();
        finish_home_close();
    }
    if (curl && tls_stopped)
        curl_global_cleanup();
    if (rom)
        romfsExit();
    if (entropy)
        sslcExit();
    if (tls_stopped) {
        if (soc_ready) socExit();
        free(soc_buffer);
    }
    const char *update_result = link_update_finish(exit_code == 0);
    link_diagnostic("Exit=%u peak=%u reserved=%u pages\n", exit_code, peak_pages, reserved_pages);
    bool log_saved = close_diagnostic();
    if (workspace && exit_code == 0 && !update_result) { gfxExit(); return 0; }
    if (workspace) {
        gfxSetDoubleBuffering(GFX_TOP,false); gfxSetDoubleBuffering(GFX_BOTTOM,false);
        consoleInit(GFX_BOTTOM,&bottom_console); consoleInit(GFX_TOP,&top_console);
    }
    consoleSelect(&top_console);
    if (!workspace) i3_ctr7_display(NULL, 0, 0);
    if (workspace || update_result) consoleClear();
    if (update_result) printf("%s\n\n%s\n", console_tr("Whats3DS update"), console_tr(update_result));
    if (cancelled) printf("\n%s\n", console_tr("Link cancelled."));
    if (first_error_len) printf("\x1b[0m\x1b[2J\x1b[HWhats3DS | %s\n\n%s\n", console_tr("Runtime error"), first_error);
    if (log_saved) printf("\n%s: /3ds/whats3ds/runtime.log\n", console_tr("Details"));
    printf("\n%s\n", console_tr("Press START to exit."));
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
    if (system_closing) finish_home_close();
    gfxExit();
    return 0;
}

int link_mode(const char *launch_path) {
    LightLock_Init(&diagnostic_lock);
    link_update_init(launch_path);
    int result;
    do { result = link_session(); } while (should_relink && !system_closing && aptMainLoop());
    if (aptShouldClose()) finish_home_close();
    return result;
}
