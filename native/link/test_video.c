#include "video.h"
#include <assert.h>
#include <stdlib.h>
#include <stdio.h>

static int frames, audio_samples;
static bool stop, portrait;

static unsigned capacity = 16<<20, playback, duration;
static int seek = -1;
unsigned video_capacity(void) {return capacity;}
VideoInfo link_video_info(void) {return (VideoInfo){.sound=true};}
void link_video_seek(unsigned ms) {seek=ms;}
bool video_low_memory(void) {return false;}
void video_compact(bool on) {(void)on;}
bool video_sound_available(void) {return true;}
bool video_seeking(void) {return seek >= 0;}
int video_take_seek(void) {int s = seek; seek = -1; return s;}
void video_reset_clock(unsigned ms) {(void)ms;}
void video_stream(unsigned w,unsigned h,unsigned ms,unsigned mode,bool sound) {
    assert(w && h);
    duration = ms;
    playback = mode;
    (void)sound;
}
void link_diagnostic(const char *format, ...) { (void)format; }
bool video_interrupted(void) { return stop; }
int video_wait(int timestamp) { assert(timestamp >= 0); return 0; }
void video_present(uint16_t *pixels, unsigned width, unsigned height) {
    assert(width > 0 && height > 0 && width <= 400 && height <= 240);
    if (!frames) printf("%ux%u\n", width, height);
    portrait = height > width;
    frames++;
    free(pixels);
}
void video_audio(int start, const int16_t *samples, unsigned count) {
    assert(start >= 0 && samples);
    audio_samples += count;
}

int main(int argc, char **argv) {
    assert(argc == 11);
    assert(video_decode(argv[1], false) == VIDEO_ENDED);
    assert(frames == 45 && audio_samples >= 47000);
    frames = audio_samples = 0;
    assert(video_decode(argv[2], false) == VIDEO_ENDED);
    assert(playback == VIDEO_LEAN && frames > 0);
    frames = 0;
    assert(video_decode(argv[2], true) == VIDEO_ENDED);
    assert(frames && !audio_samples);
    assert(video_decode(argv[3], true) == VIDEO_CODEC);
    assert(video_decode(argv[4], true) == VIDEO_CODEC);
    assert(video_decode(argv[5], true) == VIDEO_INVALID);
    for (int i=6; i<argc; i++) {
        frames = audio_samples = 0;
        assert(video_decode(argv[i], false) == VIDEO_ENDED);
        assert(frames == 15 && portrait == (i == 8 || i == 10));
        assert((audio_samples > 0) == (i <= 8));
    }
    frames = 0;
    seek = 1500;
    assert(video_decode(argv[1],false)==VIDEO_ENDED);
    assert(frames >= 21 && frames <= 23 && duration==3000);
    capacity = 600000;
    assert(video_decode(argv[1],false)==VIDEO_ENDED && playback==VIDEO_KEYS);
    capacity = 200000;
    frames = audio_samples = 0;
    assert(video_decode(argv[1],false)==VIDEO_ENDED && playback==VIDEO_AUDIO && !frames && audio_samples);
    stop = true;
    assert(video_decode(argv[1], true) == VIDEO_STOPPED);
    return 0;
}
