SDK := /opt/devkitpro
CC := $(SDK)/devkitARM/bin/arm-none-eabi-gcc
GEN := build/link-c
OBJ := build/link-objects
W2C2 := build/tools/w2c2
ARCH := -march=armv6k -mfloat-abi=hard -mtp=soft -mtune=mpcore
FLAGS := $(ARCH) -std=gnu11 -Os -D__3DS__ -I$(SDK)/libctru/include -I$(SDK)/portlibs/3ds/include -I$(GEN) -I$(W2C2)/w2c2 -I$(W2C2)/wasi -Ibuild/sqlite3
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

build/whats3ds.3dsx: build/whats3ds.elf $(GEN)/romfs/initial.bin build/whats3ds.smdh
	$(SDK)/tools/bin/3dsxtool $< $@ --smdh=build/whats3ds.smdh --romfs=$(GEN)/romfs
build/whats3ds.elf: native/link/Makefile $(OBJECTS) build/sqlite3/sqlite.o native/main.c native/link/host.c native/link/database.c native/link/transport.c native/link/photo.c native/link/update.c native/link/sqlite_platform.c native/link/sqlite_platform.h native/link/bridge.h native/link/view.h native/link/texture.h native/link/emoji.h native/link/emoji_codes.h native/link/emoji.S assets/emoji/atlas.rgba8 native/wasi_clock_io.inc native/trust.S assets/certs/DigiCert_Global_Root_G2.pem assets/certs/WhatsApp_TLS_Roots.pem
	$(CC) $(FLAGS) -specs=3dsx.specs -Wl,--wrap=__libctru_exit native/main.c native/link/host.c native/link/database.c native/link/transport.c native/link/photo.c native/link/update.c native/link/sqlite_platform.c native/trust.S native/link/emoji.S $(OBJECTS) build/sqlite3/sqlite.o -L$(SDK)/portlibs/3ds/lib -L$(SDK)/libctru/lib -lcitro2d -lcitro3d -lcurl -lmbedtls -lmbedx509 -lmbedcrypto -ljpeg -lz -lctru -lm -o $@
build/sqlite3/sqlite.o: build/sqlite3/sqlite3-binding.c build/sqlite3/sqlite3-binding.h
	$(CC) $(FLAGS) -DSQLITE_THREADSAFE=0 -DSQLITE_OMIT_LOAD_EXTENSION -DSQLITE_OMIT_WAL -DSQLITE_OS_UNIX=1 -DSQLITE_MAX_MMAP_SIZE=0 -DSQLITE_TEMP_STORE=3 -c $< -o $@
