#pragma once
#include <stdbool.h>
#include <stdio.h>

enum { FONT_DEFAULT, FONT_LARGE, FONT_EXTRA, FONT_COUNT };
static const char font_path[] = "sdmc:/3ds/whats3ds/font-size.txt";

static int font_load(void) {
    FILE *file = fopen(font_path, "r");
    if (!file) return FONT_DEFAULT;
    int level = fgetc(file) - '0';
    bool valid = level >= 0 && level < FONT_COUNT && fgetc(file) == EOF && !ferror(file);
    fclose(file);
    return valid ? level : FONT_DEFAULT;
}

static bool font_save(int level) {
    if (level < 0 || level >= FONT_COUNT) return false;
    FILE *file = fopen(font_path, "w");
    if (!file) return false;
    bool written = fputc('0' + level, file) != EOF;
    return fclose(file) == 0 && written;
}

static int font_lines(int height, int sender, int quote, int media) {
    int lines = (179 - 17 - sender - quote - media) / height;
    int limit = media ? 3 : 9 - !!sender - (quote ? 2 : 0);
    return lines < limit ? lines : limit;
}
