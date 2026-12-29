#include "video.h"
#include <assert.h>
#include <stdlib.h>
#include <stdio.h>

static int frames, audio_samples;
static bool stop, portrait;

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
    assert(video_decode(argv[2], false) == VIDEO_RESOLUTION);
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
    stop = true;
    assert(video_decode(argv[1], true) == VIDEO_STOPPED);
    return 0;
}
