#include "bridge.h"
#include "video.h"
#include "video_file.h"
#include <3ds.h>
#include <malloc.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>

extern u32 __ctru_linear_heap_size;
static Thread worker;
static atomic_bool stopping, paused;
static atomic_uint state, position, duration, source_w, source_h, quality;
static atomic_uint level = 80;
static atomic_bool muted, buffering, has_sound;
static atomic_int requested = -1;
static unsigned max_delay, resets;
static unsigned applied_volume, peak_linear, peak_heap, presented, audio_late;
static bool preview_seek, compact, allocation_failed;
static int base_ms, lead_ms;
static uint64_t play_start;
static bool enhanced, started, audible;
static int channel, cleared, target;
static uint64_t origin;
static int16_t *ring;

typedef struct {
    uint16_t *pixels;
    int width, height, timestamp;
} Picture;

static Picture pending[2];
static unsigned queued;

// Keep large codec buffers off the Old 3DS heap and leave room for the viewer texture.
void *video_memalign(size_t alignment, size_t size) {
    if (size >= 16*1024 && linearSpaceFree() >= size + (compact ? 96 : 320)*1024) {
        void *p = linearMemAlign(size,alignment);
        if (p) return p;
    }
    void *result = memalign(alignment,size);
    if (!result && !allocation_failed) link_diagnostic("Video memory: request=%u linear=%u\n",(unsigned)size,(unsigned)linearSpaceFree());
    allocation_failed |= !result;
    return result;
}

void video_free(void *p) {
    if (p && linearGetSize(p)) linearFree(p);
    else free(p);
}

void *video_realloc(void *p, size_t size) {
    size_t old = p ? linearGetSize(p) : 0;
    if (!old) return realloc(p,size);
    void *next = video_memalign(128,size);
    if (!next) return NULL;
    memcpy(next,p,old < size ? old : size);
    linearFree(p);
    return next;
}

bool video_low_memory(void) { return allocation_failed; }
void video_compact(bool on) { compact = on; allocation_failed = false; }
bool video_sound_available(void) { return ring != NULL; }

bool video_interrupted(void) { return atomic_load(&stopping); }

static uint64_t clock_ms(void) {
    return svcGetSystemTick() / (SYSCLOCK_ARM11 / 1000);
}

VideoInfo link_video_info(void) {
    return (VideoInfo){position,duration,source_w,source_h,quality,level,muted,buffering,has_sound};
}

void link_video_seek(unsigned ms) {
    unsigned length = duration;
    if (!length) return;
    if (ms >= length) ms = length > 100 ? length-100 : 0;
    position = ms;
    buffering = true;
    requested = (int)ms;
}

void link_video_volume(unsigned volume, bool mute) {
    level = volume > 100 ? 100 : volume;
    muted = mute;
}

bool video_seeking(void) { return requested >= 0; }
int video_take_seek(void) { return atomic_exchange(&requested,-1); }

unsigned video_capacity(void) {
    void *blocks[64];
    unsigned n = 0;
    while (n < 64 && (blocks[n] = malloc(256*1024))) ++n;
    unsigned bytes = n*256*1024 + linearSpaceFree();
    while (n) free(blocks[--n]);
    return bytes > 512*1024 ? bytes-512*1024 : 0;
}

void video_stream(unsigned w, unsigned h, unsigned ms, unsigned mode, bool audio) {
    source_w = w;
    source_h = h;
    duration = ms;
    quality = mode;
    has_sound = audio && ring;
}

static void audio_enable(bool play) {
    if (!audible) return;
    CSND_SetPlayState(channel,play);
    CSND_UpdateInfo(true);
}

static void flush_audio(unsigned start, unsigned count, const int16_t *samples) {
    while (count) {
        unsigned offset = start % VIDEO_RING;
        unsigned n = count < VIDEO_RING-offset ? count : VIDEO_RING-offset;
        if (samples) {
            memcpy(ring+offset,samples,n*sizeof *ring);
            samples += n;
        } else memset(ring+offset,0,n*sizeof *ring);
        GSPGPU_FlushDataCache(ring+offset,n*sizeof *ring);
        count -= n;
        start += n;
    }
}

static void update_volume(void) {
    unsigned v = muted ? 0 : level;
    if (!audible || v == applied_volume) return;
    applied_volume = v;
    CSND_SetVol(channel,CSND_VOL(v/100.0f,0),0);
    CSND_UpdateInfo(true);
}

void video_reset_clock(unsigned ms) {
    audio_enable(false);
    audible = started = false;
    while (queued) free(pending[--queued].pixels);
    if (ring) flush_audio(0,VIDEO_RING,NULL);
    base_ms = ms;
    position = ms;
    cleared = 0;
    buffering = true;
    preview_seek = paused && quality != VIDEO_AUDIO;
}

static void sample_memory(void) {
    unsigned linear = __ctru_linear_heap_size - linearSpaceFree();
    unsigned heap = mallinfo().uordblks;
    if (heap > peak_heap) peak_heap = heap;
    if (linear > peak_linear) peak_linear = linear;
}

static void present(void) {
    if (!(presented%10)) sample_memory();
    ++presented;
    Picture p = pending[0];
    if (--queued) pending[0] = pending[1];
    int delay = (int)(clock_ms()-origin)+base_ms-p.timestamp;
    if (delay > (int)max_delay) max_delay = delay;
    if (video_interrupted() || video_seeking()) free(p.pixels);
    else link_submit_viewer(p.pixels,p.width,p.height);
}

int video_wait(int timestamp) {
    target = timestamp;
    if (!started) sample_memory();
    if (video_seeking() || preview_seek) return 0;
    if (!started) {
        started = true;
        lead_ms = quality >= VIDEO_KEYS ? 250 : 100;
        if (ring && has_sound) {
            applied_volume = muted ? 0 : level;
            audible = R_SUCCEEDED(csndPlaySound(channel,SOUND_REPEAT | SOUND_FORMAT_16BIT,
                VIDEO_RATE,applied_volume/100.0f,0.0f,ring,ring,VIDEO_RING*sizeof *ring));
        }
        origin = clock_ms();
        if (!audible) has_sound = false;
        buffering = false;
    }
    while (!video_interrupted() && !video_seeking()) {
        update_volume();
        if (atomic_load(&paused)) {
            uint64_t before = clock_ms();
            audio_enable(false);
            while (atomic_load(&paused) && !video_interrupted() && !video_seeking()) svcSleepThread(8000000);
            origin += clock_ms()-before;
            if (video_interrupted() || video_seeking()) break;
            audio_enable(true);
        }
        int now = (int)(clock_ms()-origin);
        if (audible) {
            int until = (now-40)*(VIDEO_RATE/1000);
            if (until-cleared >= 256) {
                unsigned count = until-cleared;
                flush_audio(cleared,count > VIDEO_RING ? VIDEO_RING : count,NULL);
                cleared = until;
            }
        }
        now += base_ms;
        if (!video_seeking()) position = now > (int)duration && duration ? duration : (unsigned)now;
        while (queued && pending[0].timestamp <= now) present();
        if (timestamp <= now) return now-timestamp;
        svcSleepThread(3000000);
    }
    return 0;
}

void video_present(uint16_t *pixels, unsigned width, unsigned height) {
    if (video_interrupted() || video_seeking()) { free(pixels); return; }
    if (preview_seek) {
        preview_seek = buffering = false;
        ++presented;
        link_submit_viewer(pixels,width,height);
        return;
    }
    if (queued == 2) present();
    pending[queued++] = (Picture){pixels,width,height,target+lead_ms};
}

void video_audio(int start, const int16_t *samples, unsigned count) {
    if (!audible || video_interrupted() || video_seeking()) return;
    int now = (int)(clock_ms()-origin)*(VIDEO_RATE/1000);
    start += (lead_ms - base_ms)*(VIDEO_RATE/1000);
    if (start < now + 128) {
        ++audio_late;
        if (now - start > VIDEO_RATE/10) {
            ++resets;
            video_reset_clock(target);
            video_wait(target);
            if (!audible || video_interrupted() || video_seeking()) return;
            start = lead_ms*(VIDEO_RATE/1000);
            now = 0;
        } else return;
    }
    if (start + (int)count > now + VIDEO_RING) return;
    flush_audio(start,count,samples);
}

static void play(void *unused) {
    (void)unused;
    started = audible = preview_seek = false;
    base_ms = cleared = 0;
    max_delay = resets = presented = audio_late = peak_linear = peak_heap = 0;
    video_compact(false);
    play_start = clock_ms();
    bool sound = R_SUCCEEDED(csndInit());
    if (sound && csndChannels) {
        channel = __builtin_ctz(csndChannels);
        ring = linearAlloc(VIDEO_RING*sizeof *ring);
        if (ring) memset(ring,0,VIDEO_RING*sizeof *ring);
    }
    link_diagnostic("Video worker: linear=%u sound=%d\n",(unsigned)linearSpaceFree(),ring != NULL);
    unsigned result = video_decode("file:" VIDEO_PATH,enhanced);
    audio_enable(false);
    if (sound) csndExit();
    if (ring) linearFree(ring);
    ring = NULL;
    while (queued) free(pending[--queued].pixels);
    if (result == VIDEO_ENDED && duration) position = duration;
    buffering = false;
    link_diagnostic("Video cleanup: linear=%u presented=%u late_audio=%u elapsed_ms=%u heap_peak=%u linear_peak=%u delay=%u resets=%u\n",
        (unsigned)linearSpaceFree(),presented,audio_late,(unsigned)(clock_ms()-play_start),peak_heap,peak_linear,max_delay,resets);
    atomic_store(&state,result);
}

static bool join_player(void) {
    if (!worker) return true;
    stopping = true;
    if (threadJoin(worker,2000000000LL) != 0) {
        link_diagnostic("Video stop pending\n");
        return false;
    }
    threadFree(worker);
    worker = NULL;
    state = VIDEO_STOPPED;
    return true;
}

void link_video_stop(void) {
    join_player();
    requested = -1;
    position = duration = source_w = source_h = quality = 0;
    buffering = has_sound = false;
}

void link_video_pause(void) {
    paused = true;
}

unsigned link_video_control(unsigned action) {
    if (action == 1) {
        if (!join_player()) return VIDEO_UNSUPPORTED;
        if (!video_seeking()) position = 0;
        stopping = paused = false;
        buffering = true;
        state = VIDEO_PLAYING;
        APT_CheckNew3DS(&enhanced);
        worker = threadCreate(play,NULL,160*1024,0x32,0,false);
        if (!worker) {
            link_diagnostic("Video thread allocation failed\n");
            state = VIDEO_MEMORY;
            buffering = false;
        }
    } else if (action == 2 && state == VIDEO_PLAYING) {
        paused = !paused;
    } else if (action == 3) {
        link_video_stop();
    }
    unsigned current = state;
    return current == VIDEO_PLAYING && paused ? VIDEO_PAUSED : current;
}
