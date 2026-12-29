#include "language.h"
#ifdef __3DS__
#include <3ds.h>
#endif
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "translations.inc"

#define COUNT(a) (sizeof(a) / sizeof((a)[0]))
static const char path[] = "sdmc:/3ds/whats3ds/language.txt";
static size_t current;

static void follow_console_language(void) {
#ifdef __3DS__
    u8 language = CFG_LANGUAGE_EN;
    if (R_FAILED(cfguInit())) return;
    const Result result = CFGU_GetSystemLanguage(&language);
    cfguExit();
    if (R_FAILED(result)) return;
    const char *prefix = language == CFG_LANGUAGE_ES ? "es" : language == CFG_LANGUAGE_PT ? "pt" : "en";
    for (size_t i = 0; i < COUNT(codes); i++)
        if (!strncmp(codes[i], prefix, 2)) current = i;
#endif
}

void language_load(void) {
    current = 0;
    FILE *file = fopen(path, "r");
    if (!file) {
        follow_console_language();
        return;
    }
    char code[34];
    if (fgets(code, sizeof code, file)) {
        code[strcspn(code, "\r\n")] = 0;
        for (size_t i = 0; i < COUNT(codes); i++)
            if (!strcmp(code, codes[i])) current = i;
    }
    fclose(file);
}

bool language_step(int direction) {
    current = (current + (direction < 0 ? COUNT(codes) - 1 : 1)) % COUNT(codes);
    FILE *file = fopen(path, "w");
    if (!file) return false;
    bool ok = fputs(codes[current], file) >= 0;
    return fclose(file) == 0 && ok;
}

const char *language_name(void) {
    return names[current];
}

static const char *lookup(const char *source, bool console) {
    size_t lo = 0, hi = COUNT(translations);
    while (lo < hi) {
        size_t mid = lo + (hi - lo) / 2;
        const Translation *row = &translations[mid];
        int cmp = strcmp(source, row->source);
        if (!cmp) {
            const char *const *values = console ? row->console : row->value;
            return values[current] ? values[current] : values[0] ? values[0] : source;
        }
        if (cmp < 0) hi = mid;
        else lo = mid + 1;
    }
    return source;
}

const char *tr(const char *source) { return lookup(source, false); }
const char *console_tr(const char *source) { return lookup(source, true); }

// Keep Go's status and control strings intact. The sheet compiler checks
// both format strings before they can be used with snprintf.
void translate_status(char *out, size_t size, const char *source) {
    if (!strncmp(source, "Last batch received ", 20)) {
        char *end;
        long seconds = strtol(source + 20, &end, 10);
        if (end != source + 20 && seconds >= 0 && !strcmp(end, "s ago")) {
            snprintf(out, size, tr("Last batch received %ds ago"), (int)seconds);
            return;
        }
    } else if (!strncmp(source, "Page ", 5)) {
        char *end;
        long page = strtol(source + 5, &end, 10);
        if (page > 0 && !strncmp(end, " of ", 4)) {
            long total = strtol(end + 4, &end, 10);
            if (total >= page && !*end) {
                snprintf(out, size, tr("Page %d of %d"), (int)page, (int)total);
                return;
            }
        }
    } else if (!strncmp(source, "Microphone error (", 18)) {
        char *end;
        unsigned code = strtoul(source + 18, &end, 16);
        if (!strcmp(end, ")")) {
            snprintf(out, size, tr("Microphone error (%08X)"), code);
            return;
        }
    }
    snprintf(out, size, "%s", tr(source));
}

// A real name is never translated, only the text shown when there is none.
const char *chat_name(const char *name) {
    return !strcmp(name, "Unnamed group") || !strcmp(name, "Unknown contact") ? tr(name) : name;
}

// The inbox stores media labels in brackets, followed by the original
// caption or duration. Only translate the label, never the caption.
const char *media_text(const char *body, char *out, size_t size) {
    if (!strcmp(body, "View-once photo   (Y to open)")) return tr(body);
    if (*body != '[') return body;
    const char *end = strchr(body, ']');
    if (!end || (end[1] && end[1] != ' ')) return body;
    size_t n = end + 1 - body;
    char key[32];
    if (n >= sizeof key) return body;
    memcpy(key, body, n);
    key[n] = 0;
    const char *label = tr(key);
    if (label == key) return body;
    snprintf(out, size, "%s%s", label, end + 1);
    return out;
}
