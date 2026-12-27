#!/bin/sh
set -eu
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
ffmpeg -loglevel error -f lavfi -i testsrc2=size=256x144:rate=15 -f lavfi -i anullsrc=r=32000:cl=mono -t 3 -c:v libx264 -profile:v baseline -c:a aac "$dir/clip.mp4"
ffmpeg -loglevel error -f lavfi -i testsrc2=size=640x360:rate=24 -t 1 -c:v libx264 "$dir/silent.mp4"
ffmpeg -loglevel error -f lavfi -i testsrc2=size=320x240:rate=15 -f lavfi -i anullsrc=r=8000:cl=mono -t 1 -c:v libx264 -profile:v baseline -c:a aac -movflags +faststart "$dir/qvga.mp4"
ffmpeg -loglevel error -i "$dir/qvga.mp4" -c copy -output_ts_offset 20 "$dir/offset.mp4"
ffmpeg -loglevel error -i "$dir/qvga.mp4" -c copy -metadata:s:v:0 rotate=90 "$dir/rotated.mp4"
for size in 432x256 144x256; do
    ffmpeg -loglevel error -f lavfi -i "testsrc2=size=$size:rate=15" -t 1 -c:v libx264 "$dir/$size.mp4"
done
ffmpeg -loglevel error -i "$dir/qvga.mp4" -an -c:v mpeg4 "$dir/other.mp4"
head -c 256 "$dir/clip.mp4" > "$dir/truncated.mp4"
ff=build/ffhost
if [ ! -f "$ff/libavformat/libavformat.a" ] || ! cmp -s scripts/ffmpeg-console.patch "$ff/.console.patch"; then
    mkdir -p "$ff"
    tar -xf build/tools/ffmpeg-8.1.4.tar.xz -C "$ff" --strip-components=1
    patch -d "$ff" -p1 --batch < scripts/ffmpeg-console.patch
    (cd "$ff" && ./configure --disable-everything --disable-programs --disable-doc \
        --disable-network --disable-autodetect --disable-avfilter --disable-avdevice \
        --disable-swscale --disable-swresample --disable-pthreads --disable-asm \
        --enable-decoder=h264,aac --enable-demuxer=mov --enable-protocol=file && make -j4)
    cp scripts/ffmpeg-console.patch "$ff/.console.patch"
fi
cc ${CFLAGS:-} -Wall -Werror -I"$ff" native/link/video_decode.c native/link/test_video.c \
  "$ff/libavformat/libavformat.a" "$ff/libavcodec/libavcodec.a" "$ff/libavutil/libavutil.a" -lm -o "$dir/test"
"$dir/test" "$dir/clip.mp4" "$dir/silent.mp4" internal/whatsapp/testdata/silence.m4a \
    "$dir/other.mp4" "$dir/truncated.mp4" "file:$dir/qvga.mp4" "$dir/offset.mp4" "$dir/rotated.mp4" "$dir/432x256.mp4" "$dir/144x256.mp4"
