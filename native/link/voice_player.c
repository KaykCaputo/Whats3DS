#include "voice_player.h"
#include "bridge.h"
#include <3ds.h>
#include <ogg/ogg.h>
#include <opus/opus.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>

enum {
    RATE = 16000, RING = 1 << 17, GUARD = RATE,
    START_AHEAD = RATE * 6 / 10, RESUME_AHEAD = RATE * 3 / 2, PACKET_FRAMES = RATE * 12 / 100
};

static struct {
    Thread worker;
    LightLock lock;
    atomic_bool stop, finished, failed;
    atomic_uint decoded;        // frames written since the message began
    uint8_t *data;
    size_t size;
    int16_t *ring;              // frame `base` is at index 0
    unsigned base, total, position;
    unsigned channel;
    u64 started;
    bool sound, sounding, paused;
} player;

typedef struct {
    ogg_sync_state sync;
    ogg_stream_state stream;
    ogg_page page;
    size_t offset;
    bool open;
} Reader;

static bool next_packet(Reader *r, ogg_packet *packet) {
    for (;;) {
        if (r->open) {
            const int state = ogg_stream_packetout(&r->stream, packet);
            if (state > 0) return true;
            if (state < 0) continue;
        }
        while (ogg_sync_pageout(&r->sync, &r->page) != 1) {
            size_t n = player.size - r->offset;
            if (!n) return false;
            if (n > 4096) n = 4096;
            char *buffer = ogg_sync_buffer(&r->sync, (long)n);
            if (!buffer) return false;
            memcpy(buffer, player.data + r->offset, n);
            r->offset += n;
            ogg_sync_wrote(&r->sync, (long)n);
        }
        if (!r->open) {
            if (ogg_stream_init(&r->stream, ogg_page_serialno(&r->page)) != 0) return false;
            r->open = true;
        }
        ogg_stream_pagein(&r->stream, &r->page);
    }
}

static unsigned message_frames(const uint8_t *data, size_t size, unsigned skip) {
    for (size_t at = size < 27 ? 0 : size - 26; at-- > 0;) {
        if (memcmp(data + at, "OggS", 4) || data[at + 4]) continue;
        uint64_t granule = 0;
        for (int i = 7; i >= 0; --i) granule = granule << 8 | data[at + 6 + i];
        if (granule == UINT64_MAX) continue;
        return granule > skip && granule < (uint64_t)48000 * 3600 ? (unsigned)((granule - skip) / 3) : 0;
    }
    return 0;
}

static unsigned position_now(void) {
    return player.position + (player.sounding ? (unsigned)((osGetTime() - player.started) * RATE / 1000) : 0);
}

static void put_frames(const int16_t *pcm, unsigned at, unsigned frames) {
    while (frames) {
        const unsigned index = (at - player.base) % RING;
        unsigned n = RING - index < frames ? RING - index : frames;
        if (pcm) {
            memcpy(player.ring + index, pcm, n * sizeof *pcm);
            pcm += n;
        } else memset(player.ring + index, 0, n * sizeof *player.ring);
        GSPGPU_FlushDataCache(player.ring + index, n * sizeof *player.ring);
        at += n;
        frames -= n;
    }
}

static void decode_worker(void *unused) {
    (void)unused;
    Reader reader = {0};
    ogg_sync_init(&reader.sync);
    int error = 0;
    OpusDecoder *decoder = opus_decoder_create(RATE, 1, &error);
    int16_t *pcm = malloc(PACKET_FRAMES * sizeof *pcm);
    ogg_packet packet;
    unsigned skip = 0, done = 0;
    bool ok = decoder && pcm && next_packet(&reader, &packet) && packet.bytes >= 19 &&
              !memcmp(packet.packet, "OpusHead", 8) && packet.packet[18] == 0;
    if (ok) {
        skip = (packet.packet[10] | packet.packet[11] << 8) / 3;
        opus_decoder_ctl(decoder, OPUS_SET_GAIN((int16_t)(packet.packet[16] | packet.packet[17] << 8)));
        ok = next_packet(&reader, &packet); // tags
    }
    while (ok && !atomic_load(&player.stop) && done < player.total) {
        LightLock_Lock(&player.lock);
        const bool full = done + PACKET_FRAMES + GUARD > position_now() + RING;
        LightLock_Unlock(&player.lock);
        if (full) {
            svcSleepThread(20000000ULL);
            continue;
        }
        if (!next_packet(&reader, &packet)) break;
        int frames = opus_decode(decoder, packet.packet, packet.bytes, pcm, PACKET_FRAMES, 0);
        if (frames < 0) frames = opus_decode(decoder, NULL, 0, pcm, RATE / 50, 0);
        if (frames < 0) {
            ok = false;
            break;
        }
        const unsigned drop = skip < (unsigned)frames ? skip : (unsigned)frames;
        skip -= drop;
        unsigned n = (unsigned)frames - drop;
        if (n > player.total - done) n = player.total - done;
        LightLock_Lock(&player.lock);
        put_frames(pcm + drop, done, n);
        LightLock_Unlock(&player.lock);
        done += n;
        atomic_store(&player.decoded, done);
        svcSleepThread(500000ULL);
    }
    LightLock_Lock(&player.lock);
    put_frames(NULL, done, GUARD);
    LightLock_Unlock(&player.lock);
    if (!done) atomic_store(&player.failed, true);
    atomic_store(&player.finished, true);
    if (reader.open) ogg_stream_clear(&reader.stream);
    ogg_sync_clear(&reader.sync);
    if (decoder) opus_decoder_destroy(decoder);
    free(pcm);
}

static void silence(void) {
    if (!player.sounding) return;
    LightLock_Lock(&player.lock);
    player.position = position_now();
    player.sounding = false;
    LightLock_Unlock(&player.lock);
    CSND_SetPlayState(player.channel, 0);
    CSND_UpdateInfo(true);
}

static void reverse_frames(unsigned from, unsigned to) {
    while (from + 1 < to) {
        const int16_t frame = player.ring[from];
        player.ring[from++] = player.ring[--to];
        player.ring[to] = frame;
    }
}

static bool sound(void) {
    if (!player.sound) {
        Result result = csndInit();
        if (R_FAILED(result) || !csndChannels) {
            link_diagnostic("Audio initialize: result=0x%08lx\n", (unsigned long)result);
            if (R_SUCCEEDED(result)) csndExit();
            return false;
        }
        player.channel = __builtin_ctz(csndChannels);
        player.sound = true;
    }
    LightLock_Lock(&player.lock);
    const unsigned shift = (player.position - player.base) % RING;
    if (shift) {
        reverse_frames(0, shift);
        reverse_frames(shift, RING);
        reverse_frames(0, RING);
        GSPGPU_FlushDataCache(player.ring, RING * sizeof *player.ring);
    }
    player.base = player.position;
    Result result = csndPlaySound(player.channel, SOUND_REPEAT | SOUND_FORMAT_16BIT, RATE, 1.0f, 0.0f,
                                  player.ring, player.ring, RING * sizeof *player.ring);
    if (R_SUCCEEDED(result)) {
        player.started = osGetTime();
        player.sounding = true;
    } else link_diagnostic("Audio start: result=0x%08lx\n", (unsigned long)result);
    LightLock_Unlock(&player.lock);
    return R_SUCCEEDED(result);
}

void voice_player_stop(void) {
    if (!player.ring) return;
    silence();
    atomic_store(&player.stop, true);
    if (player.worker) {
        if (threadJoin(player.worker, 2000000000LL) != 0) {
            link_diagnostic("Voice message: decoder stop pending\n");
            return;
        }
        threadFree(player.worker);
    }
    if (player.sound) csndExit();
    linearFree(player.ring);
    memset(player.data, 0, player.size);
    free(player.data);
    memset(&player, 0, sizeof player);
}

bool voice_player_start(const uint8_t *data, size_t size) {
    voice_player_stop();
    if (player.ring || size < 47 || memcmp(data, "OggS", 4)) return false;
    const size_t offset = 27u + data[26];
    if (offset + 19 > size) return false;
    const uint8_t *head = data + offset;
    if (memcmp(head, "OpusHead", 8)) return false;
    const unsigned total = message_frames(data, size, head[10] | head[11] << 8);
    if (!total) return false;
    // The guest reuses its buffer as soon as this call returns.
    player.data = malloc(size);
    player.ring = linearAlloc(RING * sizeof *player.ring);
    if (!player.data || !player.ring) {
        free(player.data);
        if (player.ring) linearFree(player.ring);
        memset(&player, 0, sizeof player);
        link_diagnostic("Voice message: not enough memory\n");
        return false;
    }
    memcpy(player.data, data, size);
    memset(player.ring, 0, RING * sizeof *player.ring);
    player.size = size;
    player.total = total;
    LightLock_Init(&player.lock);
    s32 priority = 0x30;
    svcGetThreadPriority(&priority, CUR_THREAD_HANDLE);
    player.worker = threadCreate(decode_worker, NULL, 48 * 1024, priority, 0, false);
    if (player.worker) return true;
    link_diagnostic("Voice message: could not start the decoder\n");
    voice_player_stop();
    return false;
}

unsigned voice_player_tick(void) {
    if (!player.ring || atomic_load(&player.stop)) return 0;
    const bool finished = atomic_load(&player.finished);
    const unsigned decoded = atomic_load(&player.decoded);
    const unsigned position = position_now();
    if (atomic_load(&player.failed) || (finished && position >= decoded)) {
        voice_player_stop();
        return 0;
    }
    if (!player.paused) {
        const unsigned ahead = decoded > position ? decoded - position : 0;
        if (player.sounding) {
            if (!finished && ahead < RATE / 10) silence();
        } else if (finished || ahead >= (position ? RESUME_AHEAD : START_AHEAD)) {
            if (!sound()) {
                voice_player_stop();
                return 0;
            }
        }
    }
    const unsigned percent = (unsigned)((uint64_t)position * 100 / player.total);
    return 1 + (percent > 100 ? 100 : percent);
}

unsigned voice_player_toggle(void) {
    if (!player.ring) return 0;
    player.paused = !player.paused;
    if (player.paused) {
        silence();
        return 2;
    }
    return voice_player_tick() ? 1 : 0;
}
