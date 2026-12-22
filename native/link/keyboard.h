#pragma once

#include <stdbool.h>
#include <stdio.h>
#include <string.h>

enum { LIMIT = 120, KEY_COLUMNS = 10 };
typedef enum { LETTERS, SYMBOLS, ACCENTS } KeyboardPage;

// One UTF-8 string per touch target. Byte offsets are not key positions.
static const char *const *keyboard_row(KeyboardPage page, bool shift, int row) {
    static const char *const letters[][KEY_COLUMNS] = {
        {"q","w","e","r","t","y","u","i","o","p"},
        {"a","s","d","f","g","h","j","k","l"},
        {"z","x","c","v","b","n","m"},
    };
    static const char *const upper[][KEY_COLUMNS] = {
        {"Q","W","E","R","T","Y","U","I","O","P"},
        {"A","S","D","F","G","H","J","K","L"},
        {"Z","X","C","V","B","N","M"},
    };
    static const char *const punct[][KEY_COLUMNS] = {
        {"1","2","3","4","5","6","7","8","9","0"},
        {"-","/",":",";","(",")","$","&","@","\""},
        {".",",","?","!","'","#","%","+","=","_"},
    };
    static const char *const accents[][KEY_COLUMNS] = {
        {"á","à","â","ã","ä","å","æ","ç","ñ"},
        {"é","è","ê","ë","í","ì","î","ï","ý"},
        {"ó","ò","ô","õ","ö","ú","ù","û","ü"},
    };
    static const char *const capitals[][KEY_COLUMNS] = {
        {"Á","À","Â","Ã","Ä","Å","Æ","Ç","Ñ"},
        {"É","È","Ê","Ë","Í","Ì","Î","Ï","Ý"},
        {"Ó","Ò","Ô","Õ","Ö","Ú","Ù","Û","Ü"},
    };
    if (page == SYMBOLS) return punct[row];
    if (page == ACCENTS) return shift ? capitals[row] : accents[row];
    return shift ? upper[row] : letters[row];
}

static int keyboard_left(const char *const *keys) {
    int count = 0;
    while (count < KEY_COLUMNS && keys[count]) ++count;
    return (320 - 32 * count) / 2;
}

static bool keyboard_append(char *draft, const char *key) {
    size_t used = strlen(draft), bytes = strlen(key);
    if (used + bytes > LIMIT) return false;
    memcpy(draft + used, key, bytes + 1);
    return true;
}

static const char keyboard_path[] = "sdmc:/3ds/whats3ds/keyboard.txt";

static bool keyboard_load_system(void) {
    FILE *file = fopen(keyboard_path, "r");
    if (!file) return false;
    char value[16];
    bool system = fgets(value, sizeof value, file) && !strcmp(value, "system");
    fclose(file);
    return system;
}

static bool keyboard_save_system(bool system) {
    FILE *file = fopen(keyboard_path, "w");
    if (!file) return false;
    bool written = fputs(system ? "system" : "touch", file) >= 0;
    return fclose(file) == 0 && written;
}
