#include "bridge.h"
#include "view.h"
#include <3ds.h>
#include <dirent.h>
#include <malloc.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <sys/stat.h>
#include <unistd.h>
#include <ogg/ogg.h>
#include <opus/opus.h>
#include <opus/opusfile.h>

enum { photo_limit=768*1024, voice_limit=512*1024, microphone_bytes=512*1024,
       mic_shared_bytes=0x30000, recorded_voice_limit=64*1024, photo_count=64, sticker_count=256 };
typedef struct { char path[224]; off_t size; time_t stamp; } Photo;
static Photo photos[sticker_count];
static unsigned count, selected;
static uint8_t *mic_memory, *mic_shared, *voice, *camera_jpeg;
static FILE *recording;
static const char recording_path[] = "sdmc:/3ds/whats3ds/recording.tmp";
enum { camera_width = 320, camera_height = 240, camera_bytes = camera_width * camera_height * 2 };
static struct {
    uint16_t *frames[2];
    Handle event, buffer_error, stop_event;
    Thread worker;
    atomic_bool stop;
    atomic_uint state;
    u32 transfer;
    unsigned receiving, completed;
    bool opened, active;
} camera;
static unsigned long camera_length;
static bool mic_open, mic_unsigned;
static size_t voice_length, recording_length;
static unsigned mic_read_offset, mic_data_size;
static int16_t *samples;
static unsigned playback_channel, playback_frames, playback_offset;
static uint64_t playback_started;
static bool playback_paused;
enum { playback_rate = 16000, playback_max_seconds = 90 };

static bool jpeg_name(const char *name) {
    const char *dot=strrchr(name,'.');
    return dot && (!strcasecmp(dot,".jpg") || !strcasecmp(dot,".jpeg"));
}
static int recent_first(const void *left,const void *right) {
    const Photo *a=left,*b=right;
    if(a->stamp!=b->stamp)return a->stamp>b->stamp?-1:1;
    return strcmp(b->path,a->path);
}
enum Gallery { Photos, Stickers, Sounds };
static const char sound_root[] = "sdmc:/Nintendo 3DS/private/00020500/voice/";
static enum Gallery gallery_type;
static void scan(const char *path,bool descend) {
    DIR *dir=opendir(path);
    if(!dir)return;
    for(struct dirent *entry; (entry=readdir(dir));) {
        if(entry->d_name[0]=='.')continue;
        Photo item={0};
        int n=snprintf(item.path,sizeof item.path,"%s/%s",path,entry->d_name);
        if(n<0 || (size_t)n>=sizeof item.path)continue;
        struct stat st;
        if(stat(item.path,&st)!=0)continue;
        if(S_ISDIR(st.st_mode) && descend)scan(item.path,false);
        const char *dot=strrchr(entry->d_name,'.');
        if(!S_ISREG(st.st_mode) || st.st_size<2 || st.st_size>(gallery_type==Photos?photo_limit:voice_limit))continue;
        if(gallery_type==Photos ? !jpeg_name(entry->d_name) :
           (!dot || strcasecmp(dot,gallery_type==Sounds?".m4a":".webp")!=0))continue;
        item.size=st.st_size;
        item.stamp=st.st_mtime;
        if(count<(gallery_type==Photos?photo_count:sticker_count))photos[count++]=item;
        else {
            unsigned oldest=0;
            for(unsigned i=1;i<count;i++)if(recent_first(&photos[i],&photos[oldest])>0)oldest=i;
            if(recent_first(&item,&photos[oldest])<0)photos[oldest]=item;
        }
    }
    closedir(dir);
}
static void gallery(enum Gallery type) {
    gallery_type=type;
    count=selected=0;
    if(type==Sounds) {
        for(unsigned page=1;page<=10;page++) {
            char path[sizeof sound_root+2];
            snprintf(path,sizeof path,"%s%02u",sound_root,page);
            scan(path,false);
        }
    } else if(type==Stickers) {
        scan("sdmc:/3ds/whats3ds/stickers",true);
    }
    else {
        scan("sdmc:/DCIM",true);
        scan("sdmc:/3ds/whats3ds/photos",false);
    }
    qsort(photos,count,sizeof *photos,recent_first);
}

static void stop_camera_worker(void) {
    if (!camera.worker) return;
    atomic_store(&camera.stop, true);
    svcSignalEvent(camera.stop_event);
    threadJoin(camera.worker, UINT64_MAX);
    threadFree(camera.worker);
    camera.worker = NULL;
}

static void close_camera(void) {
    stop_camera_worker();
    if (camera.active) {
        CAMU_StopCapture(PORT_CAM1);
        CAMU_ClearBuffer(PORT_CAM1);
        CAMU_Activate(SELECT_NONE);
    }
    if (camera.event) svcCloseHandle(camera.event);
    if (camera.buffer_error) svcCloseHandle(camera.buffer_error);
    if (camera.stop_event) svcCloseHandle(camera.stop_event);
    if (camera.opened) camExit();
    for (unsigned n = 0; n < 2; ++n) {
        if (camera.frames[n]) linearFree(camera.frames[n]);
    }
    memset(&camera, 0, sizeof camera);
    link_submit_camera_frame(NULL, 0, 0);
}

static Result receive_camera_frame(void) {
    return CAMU_SetReceiving(&camera.event, camera.frames[camera.receiving],
                             PORT_CAM1, camera_bytes, (s16)camera.transfer);
}

static void camera_worker(void *unused) {
    (void)unused;
    unsigned failures = 0;
    Result result = 0;
    while (!atomic_load(&camera.stop)) {
        Handle events[] = {camera.event, camera.buffer_error, camera.stop_event};
        s32 ready = -1;
        result = svcWaitSynchronizationN(&ready, events, 3, false, 1200000000ULL);
        svcCloseHandle(camera.event);
        camera.event = 0;
        if (atomic_load(&camera.stop)) break;
        if (result == 0 && ready == 0) {
            camera.completed = camera.receiving;
            camera.receiving ^= 1;
            result = receive_camera_frame();
            if (R_FAILED(result)) break;
            link_submit_camera_frame(camera.frames[camera.completed], camera_width, camera_height);
            atomic_store(&camera.state, 2);
            failures = 0;
            continue;
        }
        if (++failures > 4) break;
        if (failures == 1)
            link_diagnostic("Camera frame interrupted: wait=0x%08lx event=%ld\n",
                            (unsigned long)result, (long)ready);
        if (result == 0 && ready == 1) {
            // Rearm the buffer before restarting capture after the service's
            // buffer interrupt, while leaving its configured port active.
            svcClearEvent(camera.buffer_error);
            result = receive_camera_frame();
            if (R_SUCCEEDED(result)) result = CAMU_StartCapture(PORT_CAM1);
        } else {
            // A timeout can leave an in-flight transfer. Stop and clear it
            // before using the buffer again.
            result = CAMU_StopCapture(PORT_CAM1);
            if (R_SUCCEEDED(result)) result = CAMU_ClearBuffer(PORT_CAM1);
            svcClearEvent(camera.buffer_error);
            if (R_SUCCEEDED(result)) result = CAMU_StartCapture(PORT_CAM1);
            if (R_SUCCEEDED(result)) result = receive_camera_frame();
        }
        if (R_FAILED(result)) break;
    }
    if (!atomic_load(&camera.stop)) {
        link_diagnostic("Camera preview stopped: result=0x%08lx retries=%u\n", (unsigned long)result, failures);
        atomic_store(&camera.state, 0);
    }
}

static bool open_camera(bool front) {
    close_camera();
    camera.frames[0] = linearMemAlign(camera_bytes, 0x1000);
    camera.frames[1] = linearMemAlign(camera_bytes, 0x1000);
    if (!camera.frames[0] || !camera.frames[1]) {
        link_diagnostic("Camera frame allocation failed\n");
        close_camera();
        return false;
    }
    const u32 source = front ? SELECT_IN1 : SELECT_OUT1;
    Result result = camInit();
    camera.opened = R_SUCCEEDED(result);
    if (R_SUCCEEDED(result)) result = CAMU_SetSize(source, SIZE_QVGA, CONTEXT_A);
    if (R_SUCCEEDED(result)) result = CAMU_SetOutputFormat(source, OUTPUT_RGB_565, CONTEXT_A);
    if (R_SUCCEEDED(result)) result = CAMU_SetFrameRate(source, FRAME_RATE_15_TO_5);
    if (R_SUCCEEDED(result)) result = CAMU_SetTrimming(PORT_CAM1, false);
    if (R_SUCCEEDED(result)) result = CAMU_GetMaxBytes(&camera.transfer, camera_width, camera_height);
    if (R_SUCCEEDED(result)) result = CAMU_SetTransferBytes(PORT_CAM1, camera.transfer, camera_width, camera_height);
    if (R_SUCCEEDED(result)) {
        result = CAMU_Activate(source);
        camera.active = R_SUCCEEDED(result);
    }
    if (R_SUCCEEDED(result)) result = CAMU_GetBufferErrorInterruptEvent(&camera.buffer_error, PORT_CAM1);
    if (R_SUCCEEDED(result)) result = CAMU_ClearBuffer(PORT_CAM1);
    if (R_SUCCEEDED(result)) result = CAMU_StartCapture(PORT_CAM1);
    if (R_SUCCEEDED(result)) result = receive_camera_frame();
    if (R_FAILED(result)) {
        link_diagnostic("Camera %s start: result=0x%08lx\n", front ? "front" : "rear", (unsigned long)result);
        close_camera();
        return false;
    }
    if (R_FAILED(svcCreateEvent(&camera.stop_event, RESET_ONESHOT))) {
        close_camera();
        return false;
    }
    atomic_store(&camera.state, 1);
    camera.worker = threadCreate(camera_worker, NULL, 12 * 1024, 0x32, 0, false);
    if (!camera.worker) {
        close_camera();
        return false;
    }
    return true;
}

static bool capture_photo(void) {
    if (atomic_load(&camera.state) != 2) return false;
    stop_camera_worker();
    free(camera_jpeg);
    camera_jpeg = NULL;
    camera_length = 0;
    bool ok = link_encode_camera(camera.frames[camera.completed], camera_width,
                                 camera_height, &camera_jpeg, &camera_length);
    close_camera();
    return ok;
}

void link_reserve_microphone(void) {
    mic_memory = memalign(0x1000, mic_shared_bytes);
    if (!mic_memory) link_diagnostic("Could not reserve microphone buffers\n");
}

void link_release_microphone(void) {
    free(mic_memory);
    mic_memory = NULL;
}

static void stop_sampling(void) {
    if(mic_shared) {
        if (mic_open) {
            MICU_StopSampling();
            micExit();
            mic_open = false;
        }
        memset(mic_shared,0,mic_shared_bytes);
        mic_shared=NULL;
    }
}
static void stop_recording(void) {
    stop_sampling();
    if (recording) {
        fclose(recording);
        unlink(recording_path);
        recording = NULL;
    }
    recording_length = 0;
}

static void collect_samples(void) {
    if (!mic_shared || !recording || !mic_data_size) return;
    unsigned end = micGetLastSampleOffset() % mic_data_size;
    unsigned available = (end + mic_data_size - mic_read_offset) % mic_data_size;
    size_t room = microphone_bytes - recording_length;
    if (available > room) available = (unsigned)room;
    unsigned first = available;
    if (first > mic_data_size - mic_read_offset) first = mic_data_size - mic_read_offset;
    if (fwrite(mic_shared + mic_read_offset, 1, first, recording) != first ||
        fwrite(mic_shared, 1, available - first, recording) != available - first) {
        link_diagnostic("Could not write microphone samples to SD\n");
        stop_recording();
        return;
    }
    recording_length += available;
    mic_read_offset = (mic_read_offset + available) % mic_data_size;
}

static void stop_playback(void) {
    if (!samples) return;
    CSND_SetPlayState(playback_channel, 0);
    CSND_UpdateInfo(true);
    csndExit();
    linearFree(samples);
    samples = NULL;
}
void link_stop_audio(void) {
    stop_recording();
    stop_playback();
}
void link_clear_attachment(void) {
    close_camera();
    link_stop_audio();
    if(voice)memset(voice,0,voice_length);
    free(voice);
    voice=NULL;
    voice_length=0;
    count=selected=0;
    free(camera_jpeg);
    camera_jpeg = NULL;
    camera_length = 0;
}

static bool append_page(ogg_page *page) {
    size_t total=page->header_len+page->body_len;
    if (total > recorded_voice_limit - voice_length) return false;
    memcpy(voice+voice_length,page->header,page->header_len);
    memcpy(voice+voice_length+page->header_len,page->body,page->body_len);
    voice_length+=total;
    return true;
}
static bool packet(ogg_stream_state *stream,unsigned char *data,long size,int index,
                   int64_t granule,bool last,bool flush) {
    ogg_packet pkt={.packet=data,.bytes=size,.b_o_s=index==0,.e_o_s=last,
                    .granulepos=granule,.packetno=index};
    if(ogg_stream_packetin(stream,&pkt)!=0)return false;
    ogg_page page;
    while((flush?ogg_stream_flush(stream,&page):ogg_stream_pageout(stream,&page))>0)
        if(!append_page(&page))return false;
    return true;
}
static U32 encode_recording(void) {
    if(!recording)return 0;
    collect_samples();
    stop_sampling();
    unsigned captured=recording_length/2;
    if (!recording || captured < 320 || fseek(recording, 0, SEEK_SET) != 0) {
        stop_recording();
        return 0;
    }
    free(voice);
    voice=malloc(recorded_voice_limit);
    voice_length=0;
    int error;
    OpusEncoder *encoder=opus_encoder_create(16000,1,OPUS_APPLICATION_VOIP,&error);
    ogg_stream_state stream;
    if(!voice || !encoder || ogg_stream_init(&stream,(int)osGetTime())!=0) {
        if(encoder)opus_encoder_destroy(encoder);
        stop_recording();
        return 0;
    }
    opus_encoder_ctl(encoder,OPUS_SET_BITRATE(16000));
    opus_encoder_ctl(encoder,OPUS_SET_COMPLEXITY(1));
    opus_int32 lookahead=0;
    opus_encoder_ctl(encoder,OPUS_GET_LOOKAHEAD(&lookahead));
    unsigned skip=lookahead*3;
    unsigned char head[19]={'O','p','u','s','H','e','a','d',1,1,skip,skip>>8,0x80,0x3e};
    unsigned char tags[16]={'O','p','u','s','T','a','g','s'};
    bool ok=packet(&stream,head,sizeof head,0,0,false,true) &&
            packet(&stream,tags,sizeof tags,1,0,false,true);
    // Read only the samples for the current Opus frame. Adjacent frames may
    // skip input samples when resampling 16.36 kHz to 16 kHz.
    int16_t input[336];
    unsigned duration=(uint64_t)captured*1600000/1636448;
    unsigned frames=(duration+lookahead+319)/320;
    unsigned next_sample = 0;
    for(unsigned frame=0;ok && frame<frames;frame++) {
        int16_t pcm[320] = {0};
        unsigned at = frame * 320;
        if (at < duration) {
            unsigned count = duration - at;
            if (count > 320) count = 320;
            unsigned last = (uint64_t)(at + count - 1) * 1636448 / 1600000;
            unsigned needed = last - next_sample + 1;
            if (needed > sizeof input / sizeof *input ||
                fread(input, sizeof *input, needed, recording) != needed) {
                ok = false;
                break;
            }
            for (unsigned i = 0; i < count; ++i) {
                unsigned sample = (uint64_t)(at + i) * 1636448 / 1600000 - next_sample;
                pcm[i] = mic_unsigned ? (int16_t)(input[sample] ^ 0x8000) : input[sample];
            }
            next_sample = last + 1;
        }
        unsigned char data[400];
        int bytes=opus_encode(encoder,pcm,320,data,sizeof data);
        bool last=frame+1==frames;
        ok=bytes>0 && packet(&stream,data,bytes,frame+2,last?duration*3+skip:(frame+1)*960,last,last);
    }
    ogg_stream_clear(&stream);
    opus_encoder_destroy(encoder);
    stop_recording();
    if(!ok){free(voice);voice=NULL;voice_length=0;return 0;}
    return (duration+15999)/16000;
}

static bool play_remaining(void) {
    if (playback_offset >= playback_frames) return false;
    Result result = csndPlaySound(playback_channel, SOUND_ONE_SHOT | SOUND_FORMAT_16BIT,
                                 playback_rate, 1.0f, 0.0f, samples + playback_offset, NULL,
                                 (playback_frames - playback_offset) * sizeof *samples);
    if (R_FAILED(result)) {
        link_diagnostic("Audio start: result=0x%08lx\n", (unsigned long)result);
        return false;
    }
    playback_started = osGetTime();
    playback_paused = false;
    return true;
}

static unsigned playback_position(void) {
    return playback_offset + (playback_paused ? 0 : (osGetTime() - playback_started) * playback_rate / 1000);
}

static U32 toggle_playback(void) {
    if (!samples) return 0;
    if (playback_paused) {
        if (play_remaining()) return 1;
        stop_playback();
        return 0;
    }
    playback_offset = playback_position() & ~1u;
    CSND_SetPlayState(playback_channel, 0);
    CSND_UpdateInfo(true);
    playback_paused = true;
    return 2;
}

U32 i3_ctr9_attachcmd(wasmModuleInstance *i,U32 command) {
    (void)i;
    if(command >= 0x100 && command-0x100 < count){selected=command-0x100;return count;}
    switch(command) {
    case 1: gallery(Photos); return count;
    case 2: if(count)selected=(selected+1)%count; return count;
    case 3: if(count)selected=(selected+count-1)%count; return count;
    case 4: case 11:
        return open_camera(command == 11);
    case 13: {
        U32 state = atomic_load(&camera.state);
        if (!state) close_camera();
        return state;
    }
    case 14: return capture_photo();
    case 15: gallery(Sounds); return count;
    case 5: {
        link_clear_attachment();
        if (!mic_memory) return 0;
        recording = fopen(recording_path, "w+b");
        if (!recording) {
            link_diagnostic("Could not open temporary recording on SD\n");
            return 2;
        }
        mic_shared = mic_memory;
        memset(mic_shared, 0, mic_shared_bytes);
        Result result = micInit(mic_shared, mic_shared_bytes);
        if (R_FAILED(result)) {
            link_diagnostic("Microphone initialize: result=0x%08lx\n", (unsigned long)result);
            stop_recording();
            return result;
        }
        mic_open = true;
        // Reserve a complete page at the end for the service's write offset.
        mic_data_size = mic_shared_bytes - 0x1000;
        mic_read_offset = 0;
        recording_length = 0;
        mic_unsigned = false;
        result = MICU_StartSampling(MICU_ENCODING_PCM16_SIGNED, MICU_SAMPLE_RATE_16360, 0, mic_data_size, true);
        if (R_FAILED(result)) {
            mic_unsigned = true;
            result = MICU_StartSampling(MICU_ENCODING_PCM16, MICU_SAMPLE_RATE_16360, 0, mic_data_size, true);
        }
        if (R_FAILED(result)) {
            link_diagnostic("Microphone start: result=0x%08lx\n", (unsigned long)result);
            stop_recording();
            return result;
        }
        return 1;
    }
    case 6: return encode_recording();
    case 10: collect_samples(); return recording_length;
    case 7: link_clear_attachment(); return 1;
    case 8: stop_playback(); return 1;
    case 9: gallery(Stickers); return count;
    case 12: return toggle_playback();
    default: return 0;
    }
}

U32 i3_ctr11_attachvoice(wasmModuleInstance *i, U32 ptr, U32 size, U32 offset) {
    if (!voice || offset >= voice_length || !size)
        return 0;
    size_t remaining = voice_length - offset;
    if (size > remaining)
        size = remaining;
    memcpy(link_buffer(i, ptr, size), voice + offset, size);
    return size;
}

U32 i3_ctr10_attachread(wasmModuleInstance *i,U32 kind,U32 ptr,U32 size) {
    if(kind==2) {
        if(!ptr)return voice_length;
        if(!voice || size!=voice_length)return 0;
        memcpy(link_buffer(i,ptr,size),voice,size);
        return size;
    }
    if (kind == 1 && camera_jpeg) {
        if (!ptr) return camera_length;
        if (size != camera_length) return 0;
        memcpy(link_buffer(i, ptr, size), camera_jpeg, size);
        return size;
    }
    if(!count)return 0;
    unsigned photo_index=selected;
    if(kind>=4 && kind<=6) {
        int index=(int)selected+(int)kind-5;
        if(index<0)index+=count;
        photo_index=(unsigned)index%count;
        if (count == 1 && kind != 5) return 0;
        if (!ptr) return VIEW_MEDIA_STRIDE - 1;
        if (size != VIEW_MEDIA_STRIDE - 1) return 0;
        return link_photo_thumbnail(photos[photo_index].path, link_buffer(i,ptr,size)) ? size : 0;
    }
    const Photo *photo=&photos[photo_index];
    if(kind==3) {
        const char *name=gallery_type==Sounds ? photo->path+strlen(sound_root) : strrchr(photo->path,'/')+1;
        if(!ptr || size<1)return 0;
        size_t n=strlen(name);
        if(n>=size)n=size-1;
        memcpy(link_buffer(i,ptr,size),name,n);
        return n;
    }
    if(!ptr)return photo->size;
    if(size!=(U32)photo->size)return 0;
    FILE *file=fopen(photo->path,"rb");
    if(!file)return 0;
    U32 n=fread(link_buffer(i,ptr,size),1,size,file);
    fclose(file);
    return n;
}

U32 i3_ctr10_voicebegin(wasmModuleInstance *i,U32 ptr,U32 size) {
    stop_playback();
    if (!size || size > voice_limit) return 0;
    int error;
    OggOpusFile *player = op_open_memory(link_buffer(i, ptr, size), size, &error);
    if (!player) {
        link_diagnostic("Voice decode: opusfile=%d\n", error);
        return 0;
    }

    ogg_int64_t total = op_pcm_total(player, -1);
    if (total <= 0 || total > (ogg_int64_t)48000 * playback_max_seconds) {
        op_free(player);
        return 0;
    }
    unsigned capacity = ((unsigned)total + 2) / 3;
    int16_t *pcm = linearAlloc(capacity * sizeof *pcm);
    if (!pcm) {
        op_free(player);
        return 0;
    }

    unsigned frames = 0, phase = 0;
    int16_t chunk[1920];
    int decoded;
    while ((decoded = op_read_stereo(player, chunk, 1920)) > 0) {
        for (int n = 0; n < decoded; ++n) {
            if (phase == 0 && frames < capacity)
                pcm[frames++] = ((int)chunk[n * 2] + chunk[n * 2 + 1]) / 2;
            phase = (phase + 1) % 3;
        }
    }
    op_free(player);
    if (decoded < 0 || !frames) {
        linearFree(pcm);
        return 0;
    }

    Result result = csndInit();
    if (R_FAILED(result) || !csndChannels) {
        link_diagnostic("Audio initialize: result=0x%08lx\n", (unsigned long)result);
        if (R_SUCCEEDED(result)) csndExit();
        linearFree(pcm);
        return 0;
    }
    playback_channel = __builtin_ctz(csndChannels);
    playback_frames = frames;
    playback_offset = 0;
    samples = pcm;
    GSPGPU_FlushDataCache(samples, frames * sizeof *samples);
    if (!play_remaining()) {
        stop_playback();
        return 0;
    }
    return 1;
}

U32 i3_ctr9_voicetick(wasmModuleInstance *i) {
    (void)i;
    if (!samples) return 0;
    unsigned position = playback_position();
    if (position >= playback_frames) {
        stop_playback();
        return 0;
    }
    return 1 + position * 100 / playback_frames;
}
