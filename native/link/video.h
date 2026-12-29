#pragma once
#include <stdbool.h>
#include <stdint.h>

enum { VIDEO_STOPPED, VIDEO_PLAYING, VIDEO_PAUSED, VIDEO_ENDED, VIDEO_UNSUPPORTED, VIDEO_LOADING,
       VIDEO_RESOLUTION, VIDEO_CODEC, VIDEO_MEMORY, VIDEO_INVALID };
enum { VIDEO_RATE = 16000, VIDEO_RING = VIDEO_RATE * 2 };

unsigned video_decode(const char *path, bool enhanced);
bool video_interrupted(void);
int video_wait(int timestamp);
void video_present(uint16_t *pixels, unsigned width, unsigned height);
void video_audio(int start, const int16_t *samples, unsigned count);
unsigned link_video_bytes(void);
void link_video_stop(void);
void link_video_pause(void);
unsigned link_video_control(unsigned action);
