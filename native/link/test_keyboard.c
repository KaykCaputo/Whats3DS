#include <assert.h>
#include "keyboard.h"
#include "font_size.h"

int main(void) {
    assert(font_load() == FONT_DEFAULT);
    for (int i=0; i<FONT_COUNT; i++) {
        assert(font_save(i) && font_load() == i);
        for (int flags=0; flags<8; flags++) {
            int sender = flags & 1 ? 15 + 2*i : 0;
            int quote = flags & 2 ? 35 + 4*i : 0;
            int media = flags & 4 ? 74 : 0;
            int height = i ? 17 + 2*i : 16;
            int lines = font_lines(height, sender, quote, media);
            assert(lines > 0 && lines <= 9 && lines*height + sender + quote + media + 17 <= 179);
        }
    }
    assert(!font_save(FONT_COUNT));
    FILE *invalid = fopen(font_path, "w");
    assert(invalid && fputs("1bad", invalid) >= 0 && fclose(invalid) == 0);
    assert(font_load() == FONT_DEFAULT);
    assert(font_save(0) && font_load() == FONT_DEFAULT);

    assert(!keyboard_load_system());
    assert(keyboard_save_system(true));
    assert(keyboard_load_system());
    assert(keyboard_save_system(false));
    assert(!keyboard_load_system());

    for (int page = LETTERS; page <= ACCENTS; ++page) {
        for (int row = 0; row < 3; ++row) {
            const char *const *lower = keyboard_row(page, false, row);
            const char *const *upper = keyboard_row(page, true, row);
            assert(keyboard_left(lower) == keyboard_left(upper));
            int columns = (320 - 2 * keyboard_left(lower)) / 32;
            for (int i = 0; i < columns; ++i)
                assert(lower[i] && *lower[i] && upper[i] && *upper[i]);
        }
    }
    char draft[LIMIT + 1] = "";
    assert(keyboard_append(draft, keyboard_row(ACCENTS, true, 0)[7]));
    assert(keyboard_append(draft, keyboard_row(ACCENTS, false, 2)[0]));
    assert(keyboard_append(draft, keyboard_row(LETTERS, false, 0)[8]));
    assert(!strcmp(draft, "Ção"));
    assert(!strcmp(keyboard_row(LETTERS, false, 1)[9], "ñ"));
    assert(!strcmp(keyboard_row(LETTERS, true, 1)[9], "Ñ"));
    assert(keyboard_left(keyboard_row(LETTERS, false, 1)) == 0);
    assert(keyboard_sentence_start("") && keyboard_sentence_start("Hola. ") && keyboard_sentence_start("¿Vienes? "));
    assert(!keyboard_sentence_start("Hola") && !keyboard_sentence_start("Hola ") && !keyboard_sentence_start("3.5"));
    memset(draft, 'a', LIMIT - 2);
    draft[LIMIT - 2] = 0;
    assert(keyboard_append(draft, "é"));
    assert(strlen(draft) == LIMIT && !keyboard_append(draft, "a"));
    draft[LIMIT - 2] = 'b';
    draft[LIMIT - 1] = 0;
    assert(!keyboard_append(draft, "ñ"));
    assert(strlen(draft) == LIMIT - 1);
    assert(keyboard_append(draft, "x"));
    return 0;
}
