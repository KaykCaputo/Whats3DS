#!/bin/sh
set -eu
cd build/tools/ffmpeg-8.1.4
./configure --enable-cross-compile --cross-prefix=/opt/devkitpro/devkitARM/bin/arm-none-eabi- \
    --arch=arm --cpu=armv6k --target-os=none --enable-small --disable-debug \
    --extra-cflags="-mfloat-abi=hard -mtp=soft -mtune=mpcore -ffunction-sections -fdata-sections -D__3DS__ -Wno-error=incompatible-pointer-types" \
    --extra-ldflags="-mfloat-abi=hard -specs=3dsx.specs -L/opt/devkitpro/libctru/lib" --extra-libs=-lctru \
    --disable-everything --disable-programs --disable-doc --disable-network --disable-autodetect \
    --disable-avfilter --disable-avdevice --disable-swscale --disable-swresample --disable-pthreads \
    --disable-asm --enable-decoder=h264,aac --enable-demuxer=mov --enable-protocol=file
make -j"${1:-4}" libavformat/libavformat.a libavcodec/libavcodec.a libavutil/libavutil.a
