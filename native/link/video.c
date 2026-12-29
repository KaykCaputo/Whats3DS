#include "bridge.h"
#include "video.h"
#include "video_file.h"
#include <3ds.h>
#include <malloc.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>

static Thread worker;
static atomic_bool stopping, paused;
static atomic_uint state;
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
    if (size >= 16*1024 && linearSpaceFree() >= size + 320*1024) {
        void *p = linearMemAlign(size,alignment);
        if (p) return p;
    }
    return memalign(alignment,size);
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

bool video_interrupted(void) { return atomic_load(&stopping); }

static uint64_t clock_ms(void) {
    return svcGetSystemTick() / (SYSCLOCK_ARM11 / 1000);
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

static void present(void) {
    Picture p = pending[0];
    if (--queued) pending[0] = pending[1];
    link_submit_viewer(p.pixels,p.width,p.height);
}

int video_wait(int timestamp) {
    target = timestamp;
    if (!started) {
        started = true;
        if (ring) {
            audible = R_SUCCEEDED(csndPlaySound(channel,SOUND_REPEAT | SOUND_FORMAT_16BIT,
                VIDEO_RATE,1.0f,0.0f,ring,ring,VIDEO_RING*sizeof *ring));
        }
        origin = clock_ms();
    }
    while (!video_interrupted()) {
        if (atomic_load(&paused)) {
            uint64_t before = clock_ms();
            audio_enable(false);
            while (atomic_load(&paused) && !video_interrupted()) svcSleepThread(8000000);
            origin += clock_ms()-before;
            if (video_interrupted()) break;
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
        while (queued && pending[0].timestamp <= now) present();
        if (timestamp <= now) return now-timestamp;
        svcSleepThread(3000000);
    }
    return 0;
}

void video_present(uint16_t *pixels, unsigned width, unsigned height) {
    if (queued == 2) present();
    pending[queued++] = (Picture){pixels,width,height,target+100};
}

void video_audio(int start, const int16_t *samples, unsigned count) {
    if (!ring || video_interrupted()) return;
    int now = (int)(clock_ms()-origin)*(VIDEO_RATE/1000);
    start += VIDEO_RATE/10;
    if (start < now + 128 || start + (int)count > now + VIDEO_RING) return;
    flush_audio(start,count,samples);
}

static void play(void *unused) {
    (void)unused;
    started = audible = false;
    cleared = 0;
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
    link_diagnostic("Video cleanup: linear=%u\n",(unsigned)linearSpaceFree());
    atomic_store(&state,result);
}

void link_video_stop(void) {
    if (!worker) return;
    atomic_store(&stopping,true);
    threadJoin(worker,UINT64_MAX);
    threadFree(worker);
    worker = NULL;
    atomic_store(&state,VIDEO_STOPPED);
}

void link_video_pause(void) {
    atomic_store(&paused,true);
}

unsigned link_video_control(unsigned action) {
    if (action == 1) {
        link_video_stop();
        atomic_store(&stopping,false);
        atomic_store(&paused,false);
        atomic_store(&state,VIDEO_PLAYING);
        APT_CheckNew3DS(&enhanced);
        worker = threadCreate(play,NULL,160*1024,0x32,0,false);
        if (!worker) {
            link_diagnostic("Video thread allocation failed\n");
            atomic_store(&state,VIDEO_MEMORY);
        }
    } else if (action == 2) {
        atomic_store(&paused,!atomic_load(&paused));
    } else if (action == 3) {
        link_video_stop();
    }
    unsigned current = atomic_load(&state);
    return current == VIDEO_PLAYING && atomic_load(&paused) ? VIDEO_PAUSED : current;
}
