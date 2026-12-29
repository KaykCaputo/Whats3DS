#include "video.h"
#include <libavformat/avformat.h>
#include <libavcodec/avcodec.h>
#include <libavutil/display.h>
#include <math.h>

void link_diagnostic(const char *format, ...);

static unsigned failure;

static bool failed(const char *stage, int error, unsigned reason) {
    if (!video_interrupted()) {
        char description[AV_ERROR_MAX_STRING_SIZE];
        av_strerror(error,description,sizeof description);
        link_diagnostic("Video %s: %d (%s)\n",stage,error,description);
    }
    failure = error == AVERROR(ENOMEM) ? VIDEO_MEMORY : reason;
    return false;
}

typedef struct {
    AVCodecContext *codec;
    AVStream *stream;
    int rotation, next_ms;
    int64_t origin_ms;
} Track;

static bool fits(int width, int height, bool enhanced) {
    int longer = enhanced ? 864 : 432, shorter = enhanced ? 496 : 256;
    return width > 0 && height > 0 && FFMAX(width,height) <= longer && FFMIN(width,height) <= shorter;
}

static bool open_track(Track *track, AVStream *stream, bool enhanced) {
    const AVCodecParameters *p = stream->codecpar;
    const AVCodec *decoder = avcodec_find_decoder(p->codec_id);
    if (!decoder) return failed("decoder",AVERROR_DECODER_NOT_FOUND,VIDEO_CODEC);
    if (p->codec_type == AVMEDIA_TYPE_VIDEO) {
        link_diagnostic("Video stream: %dx%d enhanced=%d\n",p->width,p->height,enhanced);
        if (!fits(p->width,p->height,enhanced))
            return failed("dimensions",AVERROR(EINVAL),p->width && p->height ? VIDEO_RESOLUTION : VIDEO_INVALID);
        const AVPacketSideData *matrix = av_packet_side_data_get(p->coded_side_data,
            p->nb_coded_side_data, AV_PKT_DATA_DISPLAYMATRIX);
        if (matrix && matrix->size >= 9*sizeof(int32_t)) {
            double angle = av_display_rotation_get((const int32_t *)matrix->data);
            if (isfinite(angle)) track->rotation = (4 - (int)lround(angle/90)) % 4;
        }
    }
    AVCodecContext *c = track->codec = avcodec_alloc_context3(decoder);
    int err = c ? avcodec_parameters_to_context(c,p) : AVERROR(ENOMEM);
    if (err < 0) return failed("parameters",err,VIDEO_INVALID);
    c->thread_count = 1;
    c->max_pixels = enhanced ? 864*496 : 432*256;
    c->pkt_timebase = stream->time_base;
    err = avcodec_open2(c,decoder,NULL);
    if (err < 0) return failed("open codec",err,VIDEO_CODEC);
    track->stream = stream;
    return true;
}

static uint16_t rgb565(int y, int u, int v) {
    int luma = (y-16)*298 + 128;
    unsigned r = av_clip_uint8((luma + 409*v)>>8);
    unsigned g = av_clip_uint8((luma - 100*u - 208*v)>>8);
    unsigned b = av_clip_uint8((luma + 516*u)>>8);
    return (r>>3)<<11 | (g>>2)<<5 | (b>>3);
}

static bool render(const AVFrame *f, int rotation, bool enhanced) {
    if (!fits(f->width,f->height,enhanced)) return failed("frame size",AVERROR(EINVAL),VIDEO_RESOLUTION);
    if (f->format != AV_PIX_FMT_YUV420P && f->format != AV_PIX_FMT_YUVJ420P)
        return failed("pixel format",AVERROR(ENOSYS),VIDEO_CODEC);
    int w = rotation % 2 ? f->height : f->width;
    int h = rotation % 2 ? f->width : f->height;
    int width = FFMIN(400,w), height = FFMAX(1,h*width/w);
    if (height > 240) {
        height = 240;
        width = FFMAX(1,w*height/h);
    }
    uint16_t *pixels = malloc(width * height * sizeof *pixels);
    if (!pixels) return failed("render",AVERROR(ENOMEM),VIDEO_MEMORY);
    int columns[400];
    for (int x=0; x<width; ++x) columns[x] = x*w/width;
    for (int y=0; y<height; ++y) {
        int row = y*h/height;
        for (int x=0; x<width; ++x) {
            int sx = rotation % 2 ? row : columns[x];
            int sy = rotation % 2 ? columns[x] : row;
            if (rotation == 2 || rotation == 3) sx = f->width-1-sx;
            if (rotation == 1 || rotation == 2) sy = f->height-1-sy;
            int l = f->data[0][sy*f->linesize[0]+sx];
            int u = f->data[1][(sy/2)*f->linesize[1]+sx/2]-128;
            int v = f->data[2][(sy/2)*f->linesize[2]+sx/2]-128;
            pixels[y*width+x] = rgb565(l,u,v);
        }
    }
    video_present(pixels,width,height);
    return true;
}

static void audio_frame(const AVFrame *f, int ms) {
    if (f->format != AV_SAMPLE_FMT_FLTP || f->sample_rate < 8000 ||
        f->sample_rate > 96000 || f->nb_samples <= 0 || f->nb_samples > 4096) return;
    const float *left = (float *)f->extended_data[0];
    const float *right = f->ch_layout.nb_channels > 1 ? (float *)f->extended_data[1] : left;
    int16_t pcm[8192];
    int count = (f->nb_samples * VIDEO_RATE + f->sample_rate/2) / f->sample_rate;
    if (count <= 0 || count > (int)FF_ARRAY_ELEMS(pcm) ||
        (count-1)*f->sample_rate/VIDEO_RATE >= f->nb_samples) return;
    for (int i=0; i<count; ++i) {
        int at = i*f->sample_rate/VIDEO_RATE;
        float value = (left[at]+right[at])*16384;
        pcm[i] = isfinite(value) ? (int16_t)av_clipf(value,-32768,32767) : 0;
    }
    video_audio(ms*(VIDEO_RATE/1000),pcm,count);
}

static int interrupt(void *opaque) {
    (void)opaque;
    return video_interrupted();
}

static bool decode_packet(Track *t, AVPacket *packet, AVFrame *frame, bool enhanced, bool *shown, int *end) {
    int sent = avcodec_send_packet(t->codec,packet);
    if (sent < 0 && sent != AVERROR(EAGAIN)) return failed("send",sent,VIDEO_UNSUPPORTED);
    bool video = t->codec->codec_type == AVMEDIA_TYPE_VIDEO;
    while (!video_interrupted()) {
        int result = avcodec_receive_frame(t->codec,frame);
        if (result == AVERROR(EAGAIN) && sent == AVERROR(EAGAIN)) {
            sent = avcodec_send_packet(t->codec,packet);
            if (sent < 0) return failed("retry",sent,VIDEO_UNSUPPORTED);
            continue;
        }
        if (result == AVERROR(EAGAIN) || result == AVERROR_EOF) return true;
        if (result < 0) return failed("receive",result,VIDEO_UNSUPPORTED);
        int64_t ts = frame->best_effort_timestamp;
        AVRational ms = {1,1000};
        int64_t position = ts == AV_NOPTS_VALUE ? t->next_ms :
            av_sat_sub64(av_rescale_q(ts,t->stream->time_base,ms),t->origin_ms);
        if (position < -1000 || position > 3600000 || position > t->next_ms+10000)
            return failed("timestamp",AVERROR_INVALIDDATA,VIDEO_INVALID);
        int now = FFMAX(0,position);
        int64_t duration = av_rescale_q(frame->duration,t->stream->time_base,ms);
        t->next_ms = now + (duration > 0 && duration <= 1000 ? (int)duration : 33);
        *end = FFMAX(*end,t->next_ms);
        int late = video_wait(now);
        if (video_interrupted()) return false;
        if (!video) audio_frame(frame,now);
        else if (!*shown || late < 120) {
            if (!render(frame,t->rotation,enhanced)) return false;
            *shown = true;
        }
        av_frame_unref(frame);
    }
    return false;
}

static int64_t start_ms(const Track *t) {
    if (!t->stream || t->stream->start_time == AV_NOPTS_VALUE) return INT64_MAX;
    return av_rescale_q(t->stream->start_time,t->stream->time_base,(AVRational){1,1000});
}

unsigned video_decode(const char *path, bool enhanced) {
    failure = VIDEO_UNSUPPORTED;
    av_log_set_level(AV_LOG_QUIET);
    av_max_alloc(2*1024*1024);
    AVFormatContext *input = avformat_alloc_context();
    AVPacket *packet = av_packet_alloc();
    AVFrame *frame = av_frame_alloc();
    Track video = {0}, audio = {0};
    bool shown = false, ok = false;
    int end = 0;
    if (!input || !packet || !frame) {
        failed("init",AVERROR(ENOMEM),VIDEO_MEMORY);
        goto done;
    }
    input->interrupt_callback.callback = interrupt;
    input->max_streams = 8;
    input->max_index_size = 512*1024;
    int opened = avformat_open_input(&input,path,av_find_input_format("mov"),NULL);
    if (opened < 0) {
        failed("open file/mov",opened,VIDEO_INVALID);
        goto done;
    }
    link_diagnostic("Video mov: streams=%u\n",input->nb_streams);
    for (unsigned i=0; i<input->nb_streams; ++i) {
        AVStream *s = input->streams[i];
        if (!video.stream && s->codecpar->codec_id == AV_CODEC_ID_H264) {
            if (!open_track(&video,s,enhanced)) goto done;
        } else if (!audio.codec && s->codecpar->codec_id == AV_CODEC_ID_AAC &&
                   s->codecpar->ch_layout.nb_channels <= 2) {
            open_track(&audio,s,enhanced);
        }
    }
    if (!video.stream) {
        failed("no h264",AVERROR_DECODER_NOT_FOUND,VIDEO_CODEC);
        goto done;
    }
    int64_t start = FFMIN(start_ms(&video),start_ms(&audio));
    if (start != INT64_MAX) video.origin_ms = audio.origin_ms = start;
    failure = VIDEO_UNSUPPORTED;
    link_diagnostic("Video timeline: offset=%d audio=%d rotation=%d\n",video.origin_ms != 0,audio.stream != NULL,video.rotation);
    while (!video_interrupted()) {
        int result = av_read_frame(input,packet);
        if (result == AVERROR_EOF) {
            if (!decode_packet(&video,NULL,frame,enhanced,&shown,&end) || !shown) goto done;
            if (audio.stream) decode_packet(&audio,NULL,frame,enhanced,&shown,&end);
            video_wait(end+150);
            ok = !video_interrupted();
            break;
        }
        if (result < 0) {
            failed("demux",result,VIDEO_INVALID);
            break;
        }
        AVStream *stream = input->streams[packet->stream_index];
        if (stream == video.stream && !decode_packet(&video,packet,frame,enhanced,&shown,&end)) break;
        if (stream == audio.stream && !decode_packet(&audio,packet,frame,enhanced,&shown,&end)) audio.stream = NULL;
        av_packet_unref(packet);
    }
done:
    avcodec_free_context(&video.codec);
    avcodec_free_context(&audio.codec);
    av_frame_free(&frame);
    av_packet_free(&packet);
    avformat_close_input(&input);
    unsigned status = video_interrupted() ? VIDEO_STOPPED : ok ? VIDEO_ENDED : failure;
    link_diagnostic("Video done: state=%u rendered=%d end_ms=%d\n",status,shown,end);
    return status;
}
