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

enum { VIDEO_FULL, VIDEO_LEAN, VIDEO_KEYS, VIDEO_AUDIO };
typedef struct {
    unsigned position, duration, width, height, mode, volume;
    bool muted, buffering, sound;
} VideoInfo;

VideoInfo link_video_info(void);
void link_video_seek(unsigned ms);
void link_video_volume(unsigned volume, bool mute);
unsigned video_capacity(void);
void video_stream(unsigned w, unsigned h, unsigned duration, unsigned mode, bool audio);
bool video_seeking(void);
int video_take_seek(void);
void video_reset_clock(unsigned ms);
bool video_sound_available(void);
bool video_low_memory(void);
void video_compact(bool on);
