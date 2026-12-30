SDK := /opt/devkitpro
CC := $(SDK)/devkitARM/bin/arm-none-eabi-gcc
GEN := build/link-c
OBJ := build/link-objects
W2C2 := build/tools/w2c2
ARCH := -march=armv6k -mfloat-abi=hard -mtp=soft -mtune=mpcore
FLAGS := $(ARCH) -std=gnu11 -Os -D__3DS__ -I$(SDK)/libctru/include -I$(SDK)/portlibs/3ds/include -I$(SDK)/portlibs/3ds/include/opus -I$(GEN) -I$(W2C2)/w2c2 -I$(W2C2)/wasi -Ibuild/sqlite3
FF := build/tools/ffmpeg-8.1.4
FF_CODECS := $(FF)/libavformat/libavformat.a $(FF)/libavcodec/libavcodec.a
FF_LIBS := $(FF_CODECS) build/libvideoutil.a
$(FF_CODECS) $(FF)/libavutil/libavutil.a &: scripts/build-video.sh $(FF)/configure $(FF)/.console.patch
	sh scripts/build-video.sh 4
build/libvideoutil.a: $(FF)/libavutil/libavutil.a native/link/Makefile
	$(SDK)/devkitARM/bin/arm-none-eabi-objcopy --redefine-sym memalign=video_memalign --redefine-sym free=video_free --redefine-sym realloc=video_realloc $< $@
WEBP := build/tools/libwebp-1.6.0
WEBP_ALLOCATORS := --redefine-sym malloc=sticker_malloc --redefine-sym calloc=sticker_calloc --redefine-sym free=sticker_free
WEBP_LIB := build/libstickerdecoder.a
WEBP_RAW := $(WEBP)/src/.libs/libwebpdecoder.a
OBJECTS := $(patsubst $(GEN)/%.c,$(OBJ)/%.o,$(wildcard $(GEN)/*.c))
.PHONY: objects
objects: $(OBJECTS)
$(OBJ)/%.o: $(GEN)/%.c $(GEN)/link.h
	@mkdir -p $(OBJ)
	@$(CC) $(FLAGS) -w -c $< -o $@

.PHONY: package
package: build/whats3ds.3dsx
build/whats3ds.smdh: assets/icon.png assets/icon-small.png native/link/Makefile
	@mkdir -p $(@D)
	$(SDK)/tools/bin/smdhtool --create "Whats3DS" "Linked-device messaging" "Whats3DS" $< $@ assets/icon-small.png

build/whats3ds.3dsx: build/whats3ds.elf $(GEN)/romfs/initial.bin $(GEN)/romfs/emoji.rgba4 $(GEN)/romfs/libwebp-license.txt $(GEN)/romfs/ffmpeg-license.txt build/whats3ds.smdh
	$(SDK)/tools/bin/3dsxtool $< $@ --smdh=build/whats3ds.smdh --romfs=$(GEN)/romfs
$(GEN)/romfs/emoji.rgba4: assets/emoji/atlas.rgba4
	cp $< $@
$(GEN)/romfs/ffmpeg-license.txt: $(FF)/COPYING.LGPLv2.1
	cp $< $@
$(GEN)/romfs/libwebp-license.txt: $(WEBP)/COPYING
	cp $< $@
$(WEBP_LIB): $(WEBP_RAW) native/link/Makefile
	$(SDK)/devkitARM/bin/arm-none-eabi-objcopy $(WEBP_ALLOCATORS) $< $@

$(WEBP_RAW): $(WEBP)/configure
	cd $(WEBP) && CC=$(CC) AR=$(SDK)/devkitARM/bin/arm-none-eabi-ar RANLIB=$(SDK)/devkitARM/bin/arm-none-eabi-ranlib CFLAGS="$(ARCH) -Os" ./configure --host=arm-none-eabi --disable-shared --enable-static --enable-libwebpdecoder --disable-threading --disable-neon --disable-sse2 --disable-sse4.1
	$(MAKE) -C $(WEBP)/src/dec libwebpdecode.la
	$(MAKE) -C $(WEBP)/src/dsp libwebpdspdecode.la
	$(MAKE) -C $(WEBP)/src/utils libwebputilsdecode.la
	$(MAKE) -C $(WEBP)/src libwebpdecoder.la

build/translations.inc: assets/translations.csv scripts/translations.py
	python3 scripts/translations.py $< $@

build/whats3ds.elf: $(FF_LIBS) native/link/video.h native/link/video.c native/link/video_decode.c build/translations.inc native/link/language.h $(WEBP_LIB) native/link/Makefile $(OBJECTS) build/sqlite3/sqlite.o native/main.c native/link/language.c native/link/host.c native/link/database.c native/link/transport.c native/link/photo.c native/link/photo_png.c native/link/sticker.c native/link/webp_memory.c native/link/jpeg_scratch.c native/link/media_file.c native/link/video_file.h native/link/attachments.c native/link/lid.c native/link/lid.h native/link/voice_player.c native/link/voice_player.h native/link/update.c native/link/sqlite_platform.c native/link/sqlite_platform.h native/link/bridge.h native/link/view.h native/link/keyboard.h native/link/font_size.h native/link/texture.h native/link/emoji.h native/link/emoji_codes.h native/wasi_clock_io.inc native/trust.S assets/certs/DigiCert_Global_Root_G2.pem assets/certs/WhatsApp_TLS_Roots.pem assets/certs/GitHub_TLS_Roots.pem
	$(CC) $(FLAGS) -Ibuild -I$(FF) -I$(WEBP)/src -specs=3dsx.specs -Wl,--gc-sections native/link/video.c native/link/video_decode.c native/main.c native/link/language.c native/link/host.c native/link/database.c native/link/transport.c native/link/photo.c native/link/photo_png.c native/link/sticker.c native/link/webp_memory.c native/link/jpeg_scratch.c native/link/media_file.c native/link/attachments.c native/link/lid.c native/link/voice_player.c native/link/update.c native/link/sqlite_platform.c native/trust.S $(OBJECTS) build/sqlite3/sqlite.o -L$(SDK)/portlibs/3ds/lib -L$(SDK)/libctru/lib -lcitro2d -lcitro3d -lcurl -lmbedtls -lmbedx509 -lmbedcrypto -Wl,--wrap=jpeg_open_backing_store -ljpeg -lpng -lopus -logg -lz $(FF_LIBS) -lctru $(WEBP_LIB) -lm -o $@
build/sqlite3/sqlite.o: build/sqlite3/sqlite3-binding.c build/sqlite3/sqlite3-binding.h native/link/Makefile
	$(CC) $(FLAGS) -DSQLITE_THREADSAFE=0 -DSQLITE_OMIT_LOAD_EXTENSION -DSQLITE_OMIT_WAL -DSQLITE_OS_UNIX=1 -DSQLITE_MAX_MMAP_SIZE=0 -DSQLITE_TEMP_STORE=1 -DSQLITE_UNLINK_AFTER_CLOSE -DSQLITE_ENABLE_MEMSYS5 -c $< -o $@

.PHONY: test-sticker
test-sticker:
	cmake -S $(WEBP) -B build/webp-host -DBUILD_SHARED_LIBS=OFF
	cmake --build build/webp-host --target webpdecoder
	objcopy $(WEBP_ALLOCATORS) build/webp-host/libwebpdecoder.a build/webp-host/sticker.a
	cc -I$(SDK)/libctru/include -Dmalloc=limited_malloc -c native/link/webp_memory.c -o build/webp-host/memory.o
	cc -I$(WEBP)/src -I$(GEN) -I$(W2C2)/w2c2 -I$(W2C2)/wasi native/link/test_sticker.c native/link/sticker.c build/webp-host/memory.o build/webp-host/sticker.a -lm -o build/webp-host/test-sticker
	build/webp-host/test-sticker
