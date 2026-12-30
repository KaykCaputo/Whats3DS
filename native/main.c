#include <3ds.h>
#include <citro2d.h>
#include <math.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "link/bridge.h"
#include "link/view.h"
#include "link/video.h"
#include "link/language.h"
#include "link/lid.h"
#include "link/texture.h"
#include "link/emoji.h"
#include "link/keyboard.h"
#include "link/font_size.h"

enum {
    ACTIVE_CHAT = VIEW_ROWS,
    TABS_Y = 31,
    ROW_Y = 55,
    ROW_H = CHAT_ROW_HEIGHT,
    BAR_Y = ROW_Y + VIEW_ROWS * ROW_H,
    KEYBOARD_Y = 48,
    KEY_H = 48,
    BUTTON_H = 44
};

typedef struct {
    char text[VIEW_BODY_BYTES], sender[VIEW_SENDER];
    bool mine;
    char stamp[6];
    uint8_t receipt, media_kind, preview_slot;
    bool audio_active;
} Message;

typedef struct {
    Message history[VIEW_MESSAGES];
    int count;
    char draft[LIMIT + 1];
} Chat;

static Chat active_chat;
int link_mode(const char *launch_path);
static bool ui_open;
static LinkView live;
static bool top_dirty = true, bottom_dirty = true;
static struct { int x, y, w, h; } pressed;
static uint8_t live_avatars[(VIEW_ROWS+1)*VIEW_AVATAR_STRIDE];
static C3D_Tex avatar_tex[VIEW_ROWS+1];
static bool avatar_ready[VIEW_ROWS+1];
static C3D_Tex media_tex[VIEW_PREVIEW_SLOTS];
static bool media_ready[VIEW_PREVIEW_SLOTS];
static uint8_t live_media[VIEW_PREVIEW_SLOTS*VIEW_MEDIA_STRIDE];
static const Tex3DS_SubTexture avatar_sub={.width=40,.height=40,.left=0,.top=1,.right=40.0f/64,.bottom=1-40.0f/64};
static const Tex3DS_SubTexture media_sub={
    .width=VIEW_MEDIA_SIDE, .height=VIEW_MEDIA_SIDE, .left=0, .top=1,
    .right=VIEW_MEDIA_SIDE/64.0f, .bottom=1-VIEW_MEDIA_SIDE/64.0f
};
static bool search_menu, message_search;
static char message_query[LIMIT+1];
static bool live_post, search_editing, search_submit;
static char reply_preview[VIEW_BODY_BYTES + VIEW_SENDER + 128];
static const char *settings_error;
static bool system_keyboard;
static int notification_focus;
static bool notifications_open, settings_open, confirm_unlink, unlinking;
static int font_level, setting_focus;
static size_t page_offset;
static bool reflow;
enum { SETTING_COUNT = 5, SETTING_Y = 31, SETTING_STEP = 24, SETTING_HEIGHT = 22, UNLINK_Y = 169, UNLINK_HEIGHT = 27 };
static char search_query[LIMIT+1], search_input[LIMIT+1];
static char composed[LIMIT+1];
static C3D_RenderTarget *live_top, *live_bottom;
static uint8_t pending_photos[VIEW_PHOTO_SIZE];
static bool live_busy;
static uint32_t visible_media;
static bool photos_pending;
static C3D_Tex viewer_texture;
static Tex3DS_SubTexture viewer_sub;
static uint16_t *viewer_pixels;
static uint32_t viewer_width, viewer_height;
static bool viewer_update, viewer_ready, viewer_failed;
static const uint16_t *camera_pixels;
static uint32_t camera_width, camera_height;
static bool editing, shift;
static KeyboardPage keyboard_page;
static unsigned text_page;
static bool text_more;
static C2D_TextBuf textbuf;
static u32 background, surface, ink, muted, accent, tint;
static u32 selected_row, receipt_color, divider, quote_fill, sent_time, danger;
static u32 header, header_ink, header_action, tab_inactive, wallpaper, outgoing, action_fill;
static bool light_theme, video_fill;
static const char theme_path[] = "sdmc:/3ds/whats3ds/theme.txt";

static bool load_light_theme(void) {
    FILE *file = fopen(theme_path, "r");
    if (!file) return false;
    char value[16];
    bool light = fgets(value, sizeof value, file) && !strcmp(value, "light");
    fclose(file);
    return light;
}

static bool save_theme(bool light) {
    FILE *file = fopen(theme_path, "w");
    if (!file) return false;
    bool written = fputs(light ? "light" : "dark", file) >= 0;
    return fclose(file) == 0 && written;
}

static void apply_theme(bool light) {
    light_theme = light;
    background = light ? C2D_Color32(240,242,245,255) : C2D_Color32(12,20,26,255);
    surface = light ? C2D_Color32(255,255,255,255) : C2D_Color32(32,45,53,255);
    ink = light ? C2D_Color32(17,27,33,255) : C2D_Color32(240,244,245,255);
    muted = light ? C2D_Color32(84,101,111,255) : C2D_Color32(168,183,190,255);
    accent = light ? C2D_Color32(0,112,93,255) : C2D_Color32(74,217,140,255);
    tint = light ? C2D_Color32(211,241,231,255) : C2D_Color32(16,82,66,255);
    selected_row = light ? C2D_Color32(228,238,236,255) : C2D_Color32(38,56,65,255);
    receipt_color = light ? C2D_Color32(0,135,190,255) : C2D_Color32(104,209,250,255);
    quote_fill = light ? C2D_Color32(211,242,195,255) : C2D_Color32(12,66,54,255);
    sent_time = light ? muted : C2D_Color32(188,214,207,255);
    header = light ? C2D_Color32(0,128,105,255) : surface;
    header_ink = light ? surface : ink;
    header_action = light ? surface : accent;
    tab_inactive = light ? C2D_Color32(195,230,223,255) : muted;
    wallpaper = light ? C2D_Color32(239,234,226,255) : background;
    outgoing = light ? C2D_Color32(225,255,199,255) : tint;
    action_fill = light ? C2D_Color32(0,168,132,255) : C2D_Color32(0,150,112,255);
    divider = light ? C2D_Color32(228,232,233,255) : C2D_Color32(28,39,46,255);
    danger = light ? C2D_Color32(255,216,215,255) : C2D_Color32(115,49,56,255);
}

static void box(int x, int y, int w, int h, u32 color) {
    C2D_DrawRectSolid(x, y, 0, w, h, color);
}

static uint8_t corner_inset[21][20];

static void prepare_corners(void) {
    for (int r = 1; r <= 20; ++r)
        for (int row = 0; row < r; ++row) {
            const float up = r - row - .5f;
            corner_inset[r][row] = (uint8_t)(r - sqrtf(r * r - up * up) + .5f);
        }
}

static void rounded(int x, int y, int w, int h, int r, u32 color) {
    if (r > w / 2) r = w / 2;
    if (r > h / 2) r = h / 2;
    if (r > 20) r = 20;
    for (int row = 0; row < r;) {
        const int inset = corner_inset[r][row];
        int end = row + 1;
        while (end < r && corner_inset[r][end] == inset) ++end;
        box(x + inset, y + row, w - 2 * inset, end - row, color);
        box(x + inset, y + h - end, w - 2 * inset, end - row, color);
        row = end;
    }
    if (h > 2 * r) box(x, y + r, w, h - 2 * r, color);
}

static float glyph_advance(unsigned scalar) {
    static float latin[0x250];
    static struct { unsigned scalar; float advance; } others[256];
    float *slot = scalar < 0x250 ? &latin[scalar] : &others[scalar % 256].advance;
    if (*slot && (scalar < 0x250 || others[scalar % 256].scalar == scalar)) return *slot;
    const int index = C2D_FontGlyphIndexFromCodePoint(NULL, scalar);
    const float scale = 30.0f / fontGetGlyphInfo(fontGetSystemFont())->cellHeight;
    if (scalar >= 0x250) others[scalar % 256].scalar = scalar;
    return *slot = C2D_FontGetCharWidthInfo(NULL, index)->charWidth * scale;
}

static size_t measure(const char *s, float limit, float *width) {
    size_t used = 0;
    float total = 0;
    while (s[used]) {
        size_t n;
        const unsigned scalar = utf8_scalar(s + used, &n);
        float advance;
        if (emoji_token(s + used, &n) >= 0) advance = 14;
        else if (emoji_ready && (scalar == 0x200d || scalar == 0xfe0f)) advance = 0;
        else advance = glyph_advance(scalar) * .5f;
        if (total + advance > limit) break;
        total += advance;
        used += n;
    }
    if (width) *width = total;
    return used;
}

enum { TEXT_GLYPHS = 2560, TEXT_RUNS = 256 };
static struct { u64 key; C2D_Text text; } parsed[TEXT_RUNS];

static void forget_text(void) {
    memset(parsed, 0, sizeof parsed);
    C2D_TextBufClear(textbuf);
}

static float draw_run(const char *s, float x, float y, float size, u32 color) {
    u64 key = 14695981039346656037ULL;
    size_t length = 0;
    for (; s[length]; ++length) key = (key ^ (uint8_t)s[length]) * 1099511628211ULL;
    if (!length) return 0;
    if (!key) key = 1;
    unsigned slot = (unsigned)(key >> 32) % TEXT_RUNS;
    if (parsed[slot].key != key) {
        if (C2D_TextBufGetNumGlyphs(textbuf) + length > TEXT_GLYPHS) forget_text();
        C2D_TextParse(&parsed[slot].text, textbuf, s);
        parsed[slot].key = key;
    }
    float width, height;
    C2D_TextGetDimensions(&parsed[slot].text, size, size, &width, &height);
    C2D_DrawText(&parsed[slot].text, C2D_WithColor, x, y, 0, size, size, color);
    return width;
}

static void label(int left, int y, const char *s, u32 color, float size) {
    if (!emoji_ready) {
        draw_run(s, left, y, size, color);
        return;
    }
    char run[160];
    size_t used = 0;
    float x = left;
    while (*s) {
        size_t n;
        const unsigned scalar = utf8_scalar(s, &n);
        const int id = emoji_token(s, &n);
        const bool joiner = id < 0 && (scalar == 0x200d || scalar == 0xfe0f);
        if (used && (id >= 0 || used + n >= sizeof run)) {
            run[used] = 0;
            x += draw_run(run, x, y, size, color);
            used = 0;
        }
        if (id >= 0) {
            emoji_draw(id, x, y + 1, size * 1.75f);
            x += 28 * size;
        } else if (!joiner) {
            memcpy(run + used, s, n);
            used += n;
        }
        s += n;
    }
    if (used) {
        run[used] = 0;
        draw_run(run, x, y, size, color);
    }
}

static float width(const char *s) {
    float total;
    measure(s, 1e9f, &total);
    return total;
}

static void fit_text(char *s, float max_width) {
    s[measure(s, max_width, NULL)] = 0;
}

static void ellipsize(char *s, size_t size, float max_width) {
    const size_t whole = strlen(s);
    if (measure(s, max_width, NULL) == whole) return;
    size_t n = measure(s, max_width - width("..."), NULL);
    if (n + 4 > size) return;
    while (n && s[n - 1] == ' ') --n;
    memcpy(s + n, "...", 4);
}

static const char *wrap_line(char *line, const char *s, float max_width) {
    const size_t available = strcspn(s, "\n");
    size_t n = measure(s, max_width, NULL);
    if (n > available) n = available;
    if (!n && available) emoji_token(s, &n);
    memcpy(line, s, n);
    line[n] = 0;
    if (s[n] && s[n] != ' ' && s[n] != '\n') {
        char *space = strrchr(line, ' ');
        if (space && space != line) {
            n = (size_t)(space - line);
            line[n] = 0;
        }
    }
    s += n;
    while (*s == ' ') ++s;
    if (*s == '\n') ++s;
    return s;
}

enum { PERSON_COLORS = 10 };

static uint32_t person_hash(const char *name) {
    uint32_t hash = 2166136261u;
    while (*name) hash = (hash ^ (uint8_t)*name++) * 16777619u;
    hash ^= hash >> 15;
    hash *= 2246822519u;
    return hash ^ (hash >> 13);
}

static u32 palette_color(unsigned n) {
    static const uint8_t dark[PERSON_COLORS][3] = {
        {255,122,108}, {255,184,76}, {122,220,112}, {70,204,240}, {140,164,255},
        {206,142,255}, {255,136,204}, {60,222,188}, {240,226,104}, {204,172,140}
    };
    static const uint8_t bright[PERSON_COLORS][3] = {
        {200,44,32}, {166,96,0}, {34,128,36}, {0,112,160}, {56,74,200},
        {130,52,190}, {190,30,116}, {0,122,100}, {116,106,0}, {112,82,56}
    };
    const uint8_t *c = (light_theme ? bright : dark)[n];
    return C2D_Color32(c[0], c[1], c[2], 255);
}

static u32 person_color(const char *name) {
    static char group[sizeof live.active_name];
    static uint32_t owners[PERSON_COLORS];
    if (strcmp(group, live.active_name)) {
        snprintf(group, sizeof group, "%s", live.active_name);
        memset(owners, 0, sizeof owners);
    }
    const uint32_t hash = person_hash(name) | 1;
    for (unsigned n = 0; n < PERSON_COLORS; ++n) {
        const unsigned slot = (hash / 2 + n) % PERSON_COLORS;
        if (!owners[slot]) owners[slot] = hash;
        if (owners[slot] == hash) return palette_color(slot);
    }
    return palette_color(hash / 2 % PERSON_COLORS);
}

static void avatar(int id, int x, int y) {
    const uint8_t *photo=live_avatars+id*VIEW_AVATAR_STRIDE;
    if (photo[0] && avatar_ready[id]) {
        C2D_Image image={&avatar_tex[id],&avatar_sub};
        C2D_DrawImageAt(image,x-14,y-14,0,NULL,.7f,.7f);
        return;
    }
    const char *name=id == ACTIVE_CHAT ? live.active_name : live.chats[id].name;
    char initial[5]="?";
    if (*name) {
        size_t n;
        utf8_scalar(name,&n);
        memcpy(initial,name,n);
        initial[n]=0;
    }
    C2D_DrawCircleSolid(x,y,0,14,palette_color(person_hash(name)%PERSON_COLORS));
    label(x-(int)(width(initial)*1.16f/2),y-9,initial,
          light_theme ? surface : background,.58f);
}

// Scale translated controls to their touch targets.
static void bounded_label(int x, int y, int available, const char *s, u32 color, float size) {
    float span = width(s) * 2;
    if (span * size > available) size = available / span;
    label(x, y, s, color, size);
}

static void centered(int x, int y, int w, const char *s, u32 color, float size) {
    float span = width(s) * 2;
    if (span * size > w - 6) size = (w - 6) / span;
    label(x + (w - (int)(span * size)) / 2, y, s, color, size);
}

static void status_bar(const char *status, u32 indicator) {
    char text[121];
    translate_status(text, sizeof text, status);
    ellipsize(text, sizeof text, 365 / .92f);
    box(0, 222, 400, 18, surface);
    if (*text) {
        C2D_DrawCircleSolid(12, 231, 0, 3, indicator);
        label(21, 223, text, muted, .46f);
    }
}

static void draw_clock(float x, float y, u32 color, u32 fill) {
    C2D_DrawCircleSolid(x + 4, y + 4, 0, 5, color);
    C2D_DrawCircleSolid(x + 4, y + 4, 0, 4, fill);
    C2D_DrawLine(x + 4, y + 1, color, x + 4, y + 4, color, 1.2f, 0);
    C2D_DrawLine(x + 4, y + 4, color, x + 7, y + 4, color, 1.2f, 0);
}

static void draw_tick(float x, float y, u32 color) {
    C2D_DrawLine(x, y + 4, color, x + 3, y + 7, color, 1.4f, 0);
    C2D_DrawLine(x + 3, y + 7, color, x + 9, y, color, 1.4f, 0);
}

static float menu_size(float size) {
    return size + font_level * .04f;
}

static void top_screen(void) {
    visible_media=0;
    unsigned media_count=0;
    if (live.attachment==ATTACH_CAMERA || live.attachment==ATTACH_FILES ||
        live.attachment==ATTACH_PREVIEW) {
        if(viewer_ready) {
            C2D_Image image={&viewer_texture,&viewer_sub};
            float sx=400.0f/viewer_sub.width, sy=240.0f/viewer_sub.height;
            float scale=sx<sy?sx:sy;
            C2D_DrawImageAt(image,(400-viewer_sub.width*scale)/2,
                           (240-viewer_sub.height*scale)/2,0,NULL,scale,scale);
        } else bounded_label(18,104,364,tr(live.status),ink,.58f);
        return;
    }
    if (live.active_group & 4) {
        if (viewer_ready && !(live.video_state && link_video_info().mode == VIDEO_AUDIO)) {
            C2D_Image image={&viewer_texture,&viewer_sub};
            float sx=400.0f/viewer_sub.width, sy=240.0f/viewer_sub.height;
            float scale=live.video_state && video_fill ? fmaxf(sx,sy) : fminf(sx,sy);
            C2D_DrawImageAt(image,(400-viewer_sub.width*scale)/2,
                           (240-viewer_sub.height*scale)/2,0,NULL,scale,scale);
        } else {
            const char *message = live.status;
            if (live.video_state && !*message)
                message = link_video_info().mode == VIDEO_AUDIO ? "Audio only" : "Buffering...";
            centered(10,104,380,tr(viewer_failed ? "Display memory unavailable" : message),ink,menu_size(.60f));
        }
        return;
    }
    if ((live.active_group & 2) && media_ready[0] && live_media[0]) {
        box(0, 0, 400, 34, header);
        label(12, 4, tr("View-once photo"), header_ink, .65f);
        C2D_Image image = {&media_tex[0], &media_sub};
        C2D_DrawImageAt(image, 116, 43, 0, NULL, 3.5f, 3.5f);
        status_bar("B or Y to close", accent);
        return;
    }
    if (!live.active_name[0]) {
        box(0,0,400,34,header);
        label(12,4,"Whats3DS",header_action,.8f);
        char state[121];
        translate_status(state, sizeof state, live_busy ? "Loading chats..." : live.attachment ? "" : live.status);
        fit_text(state, 376 / 1.16f);
        label(12,100,state,muted,.58f);
        status_bar("", muted);
        return;
    }
    const Chat *chat = &active_chat;
    if (light_theme) box(0, 34, 400, 188, wallpaper);
    box(0, 0, 400, 34, header);
    avatar(ACTIVE_CHAT, 19, 17);
    char title[121]; snprintf(title,sizeof title,"%s",chat_name(live.active_name));
    const float title_size = menu_size(.65f);
    const float body_size = .55f + font_level * .07f;
    const float text_width = 290 / (body_size * 2);
    const float sender_size = menu_size(.48f), quote_size = menu_size(.46f);
    const int line_height = font_level ? 17 + font_level * 2 : 16;
    ellipsize(title,sizeof title,345/(2*title_size));
    label(41, 4, title, header_ink, title_size);
    text_more = false;
    int bottom = 217;
    for (int i = chat->count - 1; i >= 0; --i) {
        const Message *m = &chat->history[i];
        const bool anchor = i == chat->count - 1;
        char lines[10][VIEW_BODY_BYTES + 120];
        int count = 0;
        char localized[VIEW_BODY_BYTES + 120];
        const char *body = media_text(m->text, localized, sizeof localized);
        const char *start = body;
        bool has_media = m->media_kind == 1 || m->media_kind == 2;
        bool sticker = m->media_kind == 2;
        bool video = m->media_kind == 1 && (live.history[i].mine & 128);
        bool voice_message = m->media_kind == 3;
        int slot = (int)m->preview_slot - 1;
        bool has_preview = slot >= 0 && slot < VIEW_MEDIA_SLOTS && media_ready[slot] &&
                           live_media[slot*VIEW_MEDIA_STRIDE];
        if (has_media && !sticker && !strncmp(m->text, video ? "[Video]" : "[Image]", 7)) {
            body = m->text;
            start = body + 7;
            while (*start == ' ') ++start;
        } else if (has_media && sticker) {
            start = body = "";
        } else if (voice_message) {
            start = body = "";
        }
        const bool show_sender = (live.active_group & 1) && !m->mine && m->sender[0];
        const LinkViewMessage *reply = &live.history[i];
        const bool quoted = reply->quote_text[0] && !m->media_kind;
        const int quote_height = quoted ? 35 + font_level * 4 : 0;
        const int sender_height = show_sender ? 15 + font_level * 2 : 0;
        const int media_side = sticker ? 54 : 68;
        const int max_lines = font_lines(line_height, sender_height, quote_height, has_media ? media_side + 6 : 0);
        if (anchor && (text_page == UINT32_MAX || reflow)) {
            unsigned total = 0;
            const char *rest = start;
            while (*rest && (text_page == UINT32_MAX || (size_t)(rest - body) <= page_offset)) {
                rest = wrap_line(lines[0], rest, text_width);
                ++total;
            }
            text_page = total ? (total - 1) / max_lines : 0;
            reflow = false;
        }
        if (anchor) {
            for (unsigned line = 0; *start && line < text_page * max_lines; ++line)
                start = wrap_line(lines[0], start, text_width);
            page_offset = start - body;
        }
        while (*start && count < max_lines) {
            start = wrap_line(lines[count++], start, text_width);
        }
        if (anchor) text_more = *start != 0;
        int widest = 0;
        for (int j = 0; j < count; ++j) {
            int w = (int)(width(lines[j]) * (2 * body_size)) + 1;
            if (w > widest)
                widest = w;
        }
        char sender[VIEW_SENDER];
        memcpy(sender, m->sender, sizeof sender);
        if (show_sender) {
            fit_text(sender, 320 * .48f / sender_size);
            int sender_width = (int)(width(sender) * (2 * sender_size)) + 1;
            if (sender_width > widest) widest = sender_width;
        }
        char author[VIEW_SENDER], excerpt[VIEW_QUOTE + 4];
        if (quoted) {
            snprintf(author, sizeof author, "%s", reply->quote_self ? tr("You") :
                     reply->quote_author[0] ? reply->quote_author : tr("Unknown sender"));
            fit_text(author, 270 * .46f / quote_size);
            memcpy(excerpt, reply->quote_text, VIEW_QUOTE);
            ellipsize(excerpt, sizeof excerpt, 270 * .46f / quote_size);
            int w = (int)(width(author) * (2 * quote_size)) + 12;
            if (w > widest) widest = w;
            w = (int)(width(excerpt) * (2 * quote_size)) + 12;
            if (w > widest) widest = w;
        }
        int bubble = widest + 22;
        if (bubble < 72)
            bubble = 72;
        int h = count * line_height + 17 + quote_height + sender_height;
        // Leave room for the time and delivery ticks on the final line.
        if (count && !has_media && !voice_message) {
            int with_time = (int)(width(lines[count-1]) * (2 * body_size)) + (m->mine ? 73 : 54);
            if (with_time <= 345) {
                if (bubble < with_time) bubble = with_time;
                h -= 11;
            }
        }
        if (voice_message) h = 49 + sender_height;
        if (has_media) {
            if (bubble < media_side + 16) bubble = media_side + 16;
            h += media_side + 6;
        }
        if(voice_message && bubble<210)bubble=210;
        if (bottom - h < 38)
            break;
        int x = m->mine ? 390 - bubble : 10;
        u32 fill = m->mine ? outgoing : surface;
        if (light_theme) {
            int edge = m->mine ? x + bubble : x;
            int dir = m->mine ? 1 : -1;
            int y = bottom - h;
            rounded(x, y + 1, bubble, h, 7, C2D_Color32(219,215,207,255));
            C2D_DrawTriangle(edge - 8*dir, y, fill, edge + 6*dir, y, fill,
                             edge - 8*dir, y + 16, fill, 0);
        }
        rounded(x, bottom - h, bubble, h, light_theme ? 7 : 8, fill);
        int stamp_x = x + bubble - 37;
        if (m->mine) {
            stamp_x -= 19;
            u32 tick = m->receipt >= 2 ? receipt_color : muted;
            if (m->receipt == 3) {
                draw_clock(x + bubble - 18, bottom - 12, sent_time, fill);
            } else {
                draw_tick(x + bubble - 20, bottom - 12, tick);
                if (m->receipt >= 1) draw_tick(x + bubble - 15, bottom - 12, tick);
            }
        }
        label(stamp_x, bottom - 14, m->stamp,
              m->mine ? sent_time : muted, .43f);
        if (m->media_kind == 3) visible_media |= 1u << i;
        int text_y=bottom-h+2;
        if (show_sender) {
            label(x + 10, text_y, sender, person_color(m->sender), sender_size);
            text_y += sender_height;
        }
        if (quoted) {
            const u32 stripe = reply->quote_self ? accent : person_color(author);
            rounded(x + 6, text_y + 1, bubble - 12, quote_height - 4, 4,
                    m->mine ? quote_fill : background);
            box(x + 6, text_y + 2, 3, quote_height - 6, stripe);
            label(x + 16, text_y + 1, author, stripe, quote_size);
            label(x + 16, text_y + 15 + font_level * 2, excerpt, muted, quote_size);
            text_y += quote_height;
        }
        if (has_media) {
            if (media_count < VIEW_MEDIA_SLOTS) {
                ++media_count;
                visible_media |= 1u << i;
            }
            int left = x + (bubble-media_side)/2;
            if (has_preview) {
                const Tex3DS_SubTexture *sub = live_media[slot*VIEW_MEDIA_STRIDE] == 2 ? &media_sub : &avatar_sub;
                C2D_Image image={&media_tex[slot],sub};
                const float scale = (float)media_side / sub->width;
                C2D_DrawImageAt(image, left, text_y+2, 0, NULL, scale, scale);
            } else {
                rounded(left, text_y+2, media_side, media_side, 6, background);
                if (!video) centered(left, text_y+media_side/2-8, media_side, sticker ? tr("Sticker") : tr("Image"), muted, .43f);
            }
            if (video) {
                int cx = left + media_side/2, cy = text_y + 2 + media_side/2;
                C2D_DrawCircleSolid(cx,cy,0,13,C2D_Color32(0,0,0,175));
                C2D_DrawTriangle(cx-4,cy-7,0xffffffff,cx+7,cy,0xffffffff,cx-4,cy+7,0xffffffff,0);
            }
            text_y += media_side + 6;
        }
        if(voice_message) {
            C2D_DrawCircleSolid(x+20,text_y+14,0,10,accent);
            if (m->audio_active && (live.media_flags & AUDIO_PLAYING)) {
                box(x+16,text_y+9,3,10,ink);
                box(x+21,text_y+9,3,10,ink);
            } else {
                C2D_DrawTriangle(x+18,text_y+8,x+18,text_y+20,x+25,text_y+14,ink,ink,ink,0);
            }
            char title[VIEW_BODY_BYTES + 120];
            const char *end = *body == '[' ? strchr(body, ']') : NULL;
            if (end) snprintf(title, sizeof title, "%.*s %s", (int)(end - body - 1), body + 1, end + 1);
            else snprintf(title, sizeof title, "%s", body);
            bounded_label(x+38,text_y+2,bubble-48,m->audio_active && (live.media_flags & AUDIO_LOADING) ? tr("Loading audio...") : title,ink,.50f);
            C2D_DrawLine(x+40,text_y+28,muted,x+bubble-14,text_y+28,muted,2,0);
            if (m->audio_active && live.audio_progress) {
                int end = x + 40 + (bubble - 54) * live.audio_progress / 100;
                C2D_DrawLine(x+40,text_y+28,accent,end,text_y+28,accent,2,0);
            }
        }
        for (int j = 0; j < count; ++j)
            label(x + 10, text_y + line_height * j, lines[j], ink, body_size);
        bottom -= h + 4;
    }
    const char *status = live.attachment ? "" : live.status;
    if (live.media_flags & AUDIO_AVAILABLE) {
        if (!strcmp(status, "Y: Open photo"))
            status = "Y: Photo  R: Audio";
        else if (!strcmp(status, "Connected") && !(live.media_flags & AUDIO_MODIFIER))
            status = "R: Play or pause audio";
    }
    if (chat->count && (text_page || text_more || (live.text_flags & (TEXT_EARLIER | TEXT_LATER))) &&
        !strcmp(status, "Connected"))
        status = "Up / Down: Scroll message";
    if (editing && reply_preview[0]) {
        box(0, 222, 400, 18, surface);
        label(10, 223, reply_preview, accent, .46f);
    } else status_bar(live_busy ? "Loading..." : status, live.online ? accent : muted);
}

static void button(int x, int y, int w, const char *s, bool primary) {
    rounded(x + 1, y + 2, w - 2, BUTTON_H - 4, 7, primary ? accent : surface);
    centered(x, y + 13, w, s, primary ? background : ink, menu_size(.53f));
}

static unsigned emoji_page, emoji_start;

enum {
    STICKER_COLS = 3, STICKER_X = 12, STICKER_Y = 36,
    STICKER_CELL_W = 92, STICKER_CELL_H = 62,
    STICKER_STEP_X = 102, STICKER_STEP_Y = 68
};

static void attachment_screen(void) {
    if (live.attachment==ATTACH_MENU) {
        button(4,0,78,tr("Emojis"),true);
        button(82,0,96,tr("Stickers"),false);
        button(178,0,100,tr("3DS Sound"),false);
        C2D_DrawLine(288,14,ink,302,28,ink,2,0);
        C2D_DrawLine(302,14,ink,288,28,ink,2,0);
        if (!emoji_ready) {
            label(12,65,tr("Emoji catalog unavailable"),muted,.52f);
        } else {
            for (unsigned n=0;n<40;n++) {
                unsigned offset=emoji_page*40+n;
                if(offset>=emoji_count)break;
                unsigned id=(emoji_start+offset)%emoji_count;
                emoji_draw(id,18+(n%8)*38,50+(n/8)*27,1.25f);
            }
        }
        if (live.status[0]) bounded_label(12,182,296,tr(live.status),muted,.47f);
        button(12,194,92,tr("Previous"),false);
        button(216,194,92,tr("Next"),false);
        char page[20];
        snprintf(page,sizeof page,"%u / %u",emoji_page+1,(emoji_count+39)/40);
        label(126,206,page,muted,.49f);
        return;
    }
    const char *title="";
    switch(live.attachment) {
    case ATTACH_FILES: case ATTACH_PREVIEW:
        title=live.media_flags & CAMERA_PHOTO ? tr("Review photo") : tr("Choose a photo"); break;
    case ATTACH_SOUND: title=tr("Nintendo 3DS Sound"); break;
    case ATTACH_CAMERA: title=tr("Camera"); break;
    case ATTACH_STICKERS: title=tr("Stickers"); break;
    case ATTACH_RECORDING: title=tr("Recording"); break;
    case ATTACH_VOICE: title=tr("Voice message"); break;
    case ATTACH_SENDING: title=tr("Sending..."); break;
    }
    if (live.attachment != ATTACH_STICKERS) label(12,8,title,ink,.70f);
    char status[121];
    translate_status(status, sizeof status, live.status);
    fit_text(status,294);
    if (live.attachment == ATTACH_STICKERS) {
        const char *sections[] = {tr("Recent"), tr("Favorites"), tr("Chat"), tr("SD")};
        unsigned active = (live.text_flags >> 5) & 3;
        box(0,0,320,30,header);
        for (unsigned i=0;i<4;i++) {
            bool selected=active==(i+1)%4;
            centered(80*i,5,80,sections[i],selected ? header_action : tab_inactive,.49f);
            if (selected) box(80*i+8,27,64,3,header_action);
        }
        if (!live.sticker_count) centered(8,90,304,status,muted,.51f);
        for (unsigned slot = 0; slot < live.sticker_count && slot < VIEW_STICKER_SLOTS; ++slot) {
            int x = STICKER_X + (slot % STICKER_COLS) * STICKER_STEP_X;
            int y = STICKER_Y + (slot / STICKER_COLS) * STICKER_STEP_Y;
            bool focused = slot == live.sticker_focus;
            if (focused) rounded(x, y, STICKER_CELL_W, STICKER_CELL_H, 8, accent);
            rounded(x + 2, y + 2, STICKER_CELL_W - 4, STICKER_CELL_H - 4, 6, surface);
            unsigned texture = VIEW_MEDIA_SLOTS + slot;
            if (media_ready[texture] && live_media[texture * VIEW_MEDIA_STRIDE]) {
                const Tex3DS_SubTexture *sub = live_media[texture * VIEW_MEDIA_STRIDE] == 2 ? &media_sub : &avatar_sub;
                C2D_Image sticker = { &media_tex[texture], sub };
                float scale=54.f/sub->width;
                C2D_DrawImageAt(sticker,x+(STICKER_CELL_W-54)/2,y+4,0,NULL,scale,scale);
            } else if (live.audio_progress & (1u << slot)) {
                centered(x, y + 24, STICKER_CELL_W, tr("Unavailable"), muted, .45f);
            } else {
                centered(x,y+20,STICKER_CELL_W,"...",muted,.5f);
            }
        }
        if (live.sticker_count) centered(10,171,300,status,muted,.48f);
        button(12, 196, 92, tr("Back"), false);
        if (live.text_flags & STICKER_PREVIOUS) button(114, 196, 92, tr("Previous"), false);
        if (live.text_flags & STICKER_NEXT) button(216, 196, 92, tr("Next"), false);
        return;
    }
    if (live.attachment == ATTACH_CAMERA) {
        bool front = (live.media_flags & CAMERA_FRONT) != 0;
        bool ready = viewer_ready && (live.media_flags & CAMERA_READY);
        label(12, 48, front ? tr("Front") : tr("Rear"), muted, .53f);
        if (*status) label(12, 78, status, muted, .48f);
        if (ready || strcmp(live.status, "Starting camera..."))
            button(88, 120, 144, ready ? tr("Switch camera") : tr("Retry"), false);
        button(12, 188, 136, tr("Back"), false);
        if (ready) button(172, 188, 136, tr("Take photo"), true);
        return;
    }
    if (live.attachment == ATTACH_SENDING) return;
    if (live.attachment == ATTACH_PREVIEW && (live.media_flags & CAMERA_PHOTO)) {
        if (*status) label(12, 56, status, muted, .48f);
        button(88, 120, 144, tr("Retake"), false);
        button(12, 188, 136, tr("Cancel"), false);
        button(172, 188, 136, tr("Send"), true);
        return;
    }
    if (live.attachment == ATTACH_SOUND || live.attachment == ATTACH_FILES || live.attachment == ATTACH_PREVIEW) {
        if (live.attachment == ATTACH_SOUND) {
            rounded(8,44,302,88,8,surface);
            C2D_DrawCircleSolid(46,88,0,23,accent);
            box(49,75,3,22,background);
            box(52,75,6,4,background);
            C2D_DrawCircleSolid(44,96,0,6,background);
            label(82,62,tr("SD"),muted,.48f);
            bounded_label(82,85,218,status,ink,.56f);
        } else {
            for (int tile = 0; tile < 3; ++tile) {
                int x = 8 + tile * 102;
                bool present = media_ready[tile] && live_media[tile * VIEW_MEDIA_STRIDE];
                rounded(x,42,96,83,tile==1?7:5,tile==1?accent:surface);
                if (present) {
                    C2D_Image thumbnail = {&media_tex[tile], &media_sub};
                    C2D_DrawImageAt(thumbnail,x+16,51,0,NULL,1.33f,1.33f);
                }
            }
            if (*status) label(12,124,status,muted,.48f);
        }
        button(8,145,138,tr("Previous"),false);
        button(182,145,128,tr("Next"),false);
        button(8,188,138,tr("Cancel"),false);
        if (live.attachment != ATTACH_SOUND || strcmp(live.status,"Could not open this file"))
            button(182,188,128,tr("Send"),true);
        return;
    }
    if (live.attachment == ATTACH_RECORDING || live.attachment == ATTACH_VOICE) {
        const bool recording = live.attachment == ATTACH_RECORDING;
        if (*status) label(12, 64, status, ink, .85f);
        if (recording) {
            C2D_DrawCircleSolid(292, 78, 0, 6, C2D_Color32(227, 97, 96, 255));
        } else {
            button(88, 112, 144, live.media_flags & AUDIO_PLAYING ? tr("Pause") : tr("Play"), false);
            C2D_DrawLine(12, 168, surface, 308, 168, surface, 3, 0);
            if (live.audio_progress)
                C2D_DrawLine(12, 168, accent, 12 + 296 * live.audio_progress / 100, 168, accent, 3, 0);
        }
        button(12, 188, 136, tr("Cancel"), false);
        button(172, 188, 136, recording ? tr("Stop") : tr("Send"), true);
    } else if (*status) {
        label(12, 57, status, muted, .48f);
    }

}

static uint32_t attachment_input(uint32_t keys,int x,int y) {
    if(live.attachment==ATTACH_SENDING)return 0;
    bool touch=keys&KEY_TOUCH;
    if(keys&KEY_B)return ATTACH_ACTION|6;
    if (live.attachment==ATTACH_MENU) {
        if(touch&&y<44&&x>=278)return ATTACH_ACTION|6;
        if(touch&&y<44&&x>=178)return ATTACH_ACTION|15;
        if(touch&&y<44&&x>=82)return ATTACH_ACTION|10;
        if((keys&KEY_LEFT) || (touch&&y>=194&&x<110)) {
            if(emoji_page>0)emoji_page--;
        } else if((keys&KEY_RIGHT) || (touch&&y>=194&&x>210)) {
            if((emoji_page+1)*40<emoji_count)emoji_page++;
        } else if(emoji_ready&&touch&&x>=10&&x<314&&y>=47&&y<182) {
            unsigned offset=emoji_page*40+((y-47)/27)*8+(x-10)/38;
            if(offset<emoji_count) {
                unsigned id=(emoji_start+offset)%emoji_count;
                const char *glyph=emoji_sequences[id];
                size_t len=strlen(active_chat.draft), add=strlen(glyph);
                if(len+add<sizeof composed) {
                    memcpy(composed,active_chat.draft,len);
                    memcpy(composed+len,glyph,add+1);
                    return ATTACH_ACTION|11;
                }
            }
        }
        return keys?2048:0;
    }
    if (live.attachment == ATTACH_STICKERS) {
        if (touch && y<30) return ATTACH_ACTION | (26+x/80);
        if (touch && y >= 196 && x < 104) return ATTACH_ACTION | 6;
        if ((live.text_flags & STICKER_PREVIOUS) &&
            ((keys & KEY_L) || (touch && y >= 196 && x >= 114 && x < 206)))
            return ATTACH_ACTION | 8;
        if ((live.text_flags & STICKER_NEXT) &&
            ((keys & KEY_R) || (touch && y >= 196 && x >= 216)))
            return ATTACH_ACTION | 7;
        if (keys & KEY_LEFT) return ATTACH_ACTION | 16;
        if (keys & KEY_RIGHT) return ATTACH_ACTION | 17;
        if (keys & KEY_UP) return ATTACH_ACTION | 18;
        if (keys & KEY_DOWN) return ATTACH_ACTION | 19;
        if ((keys & KEY_A) && live.sticker_count) return ATTACH_ACTION | 5;
        if (touch && x >= STICKER_X && y >= STICKER_Y) {
            unsigned dx = x - STICKER_X, dy = y - STICKER_Y;
            unsigned col = dx / STICKER_STEP_X, row = dy / STICKER_STEP_Y;
            unsigned slot = row * STICKER_COLS + col;
            if (col < STICKER_COLS && row < 2 && slot < live.sticker_count &&
                dx % STICKER_STEP_X < STICKER_CELL_W && dy % STICKER_STEP_Y < STICKER_CELL_H)
                return ATTACH_ACTION | (20 + slot);
        }
        return 0;
    }
    if (live.attachment==ATTACH_CAMERA) {
        if (touch && y>=188 && x<160) return ATTACH_ACTION|6;
        if (viewer_ready && (live.media_flags & CAMERA_READY) &&
            ((keys & KEY_A) || (touch && y>=188 && x>=160)))
            return ATTACH_ACTION|14;
        if (touch && x>=88 && x<232 && y>=120 && y<164 &&
            (viewer_ready || strcmp(live.status, "Starting camera..."))) {
            bool front = (live.media_flags & CAMERA_FRONT) != 0;
            bool ready = viewer_ready && (live.media_flags & CAMERA_READY);
            return ATTACH_ACTION | ((front != ready) ? 13 : 12);
        }
        return 0;
    }
    if (live.attachment==ATTACH_PREVIEW && (live.media_flags & CAMERA_PHOTO)) {
        if (touch && y>=120 && y<164 && x>=88 && x<232) return ATTACH_ACTION|7;
        if (touch && y>=188 && x<160) return ATTACH_ACTION|6;
        if ((keys & KEY_A) || (touch && y>=188 && x>=160)) return ATTACH_ACTION|5;
        return 0;
    }
    if(live.attachment==ATTACH_SOUND || live.attachment==ATTACH_FILES || live.attachment==ATTACH_PREVIEW) {
        if((keys&KEY_LEFT)||(touch&&y>=145&&y<188&&x<160))return ATTACH_ACTION|8;
        if((keys&KEY_RIGHT)||(touch&&y>=145&&y<188&&x>=160))return ATTACH_ACTION|7;
        if(live.attachment!=ATTACH_SOUND && touch&&y>=42&&y<127) {
            if(x<106)return ATTACH_ACTION|8;
            if(x>=212)return ATTACH_ACTION|7;
        }
        if(touch&&y>=188&&x<160)return ATTACH_ACTION|6;
        if((keys&KEY_A)||(touch&&y>=188&&x>=160))return ATTACH_ACTION|5;
        return 0;
    }
    if(touch&&y>=188&&x<160)return ATTACH_ACTION|6;
    if(live.attachment==ATTACH_VOICE && ((keys&KEY_Y)||(touch&&x>=88&&x<232&&y>=112&&y<156)))return ATTACH_ACTION|9;
    if(live.attachment!=ATTACH_MENU && ((keys&KEY_A)||(touch&&y>=188&&x>=160)))return ATTACH_ACTION|5;
    return 0;
}

static const char *search_hint(void) {
    return message_search ? tr("Search this chat") : tr("Name or phone number");
}

enum { RESULT_Y = 41, RESULT_H = 38 };

static void search_screen(void) {
    box(0,0,320,37,header);
    centered(4,8,68,tr("Back"),header_action,.52f);
    if (search_menu) {
        centered(75,5,170,tr("Search"),header_ink,.65f);
        button(12,52,296,tr("Search this chat"),true);
        button(12,104,296,tr("Name or phone number"),false);
        return;
    }
    char text[LIMIT+1];
    snprintf(text,sizeof text,"%s",message_query);
    fit_text(text,155);
    centered(76,8,164,text,header_ink,.50f);
    centered(242,8,74,tr("Search"),header_action,.50f);
    if (!live.count) centered(10,104,300,tr("No matching messages"),muted,.55f);
    for (int i=0;i<live.count && i<VIEW_ROWS;i++) {
        const LinkViewChat *hit=&live.chats[i];
        int y=RESULT_Y+i*RESULT_H;
        rounded(9,y,302,RESULT_H-3,7,surface);
        snprintf(text,sizeof text,"%s%s",hit->name,(hit->group & 4) ? tr("You") : "");
        fit_text(text,228);
        bounded_label(18,y+1,230,text,accent,.45f);
        label(259,y+1,hit->stamp,muted,.46f);
        snprintf(text,sizeof text,"%s",hit->preview);
        fit_text(text,276);
        bounded_label(18,y+16,284,text,ink,.50f);
    }
    if (live.active_group & RESULTS_PREV) button(9,194,145,tr("Previous"),false);
    if (live.active_group & RESULTS_NEXT) button(166,194,145,tr("Next"),false);
}

// The audio shortcut shares the tab strip when a voice message is selected.
static int filter_width(void) {
    return live.media_flags & AUDIO_AVAILABLE ? 64 : 80;
}

static void draw_search_icon(int x, int y, u32 color, u32 fill) {
    C2D_DrawCircleSolid(x, y, 0, 6, color);
    C2D_DrawCircleSolid(x, y, 0, 4, fill);
    C2D_DrawLine(x + 4, y + 4, color, x + 9, y + 9, color, 2.4f, 0);
}

static void draw_star(int x, int y, u32 color) {
    static const int8_t p[][2] = {{0,-8},{2,-3},{8,-2},{4,2},{5,8},{0,5},{-5,8},{-4,2},{-8,-2},{-2,-3}};
    for (int i = 0; i < 10; ++i) {
        const int8_t *a = p[i], *b = p[(i + 1) % 10];
        C2D_DrawTriangle(x, y, color, x + a[0], y + a[1], color, x + b[0], y + b[1], color, 0);
    }
}

static void key(int x, int y, int w, const char *s, u32 fill, u32 color, float size) {
    const bool down = pressed.w && pressed.x == x && pressed.y == y;
    rounded(x + 1, y + 2, w - 2, KEY_H - 4, 6, down ? accent : fill);
    if (s) centered(x, y + (KEY_H - (int)(30 * size)) / 2, w, s, down ? background : color, size);
}

static const int16_t control_x[] = {0, 42, 84, 126, 226, 272, 320};

static void keyboard_controls(void) {
    const int y = KEYBOARD_Y + 3 * KEY_H;
    const u32 special = light_theme ? tint : selected_row;
    const bool shifted = shift && keyboard_page != SYMBOLS;
    #define CONTROL(n) control_x[n], y, control_x[(n) + 1] - control_x[n]
    key(CONTROL(0), keyboard_page == SYMBOLS ? "ABC" : "123", special, ink, .52f);
    key(CONTROL(1), NULL, shifted ? accent : special, ink, .5f);
    key(CONTROL(2), keyboard_page == ACCENTS ? "ABC" : "áé", keyboard_page == ACCENTS ? accent : special,
        keyboard_page == ACCENTS ? background : ink, .56f);
    key(CONTROL(3), tr("Space"), surface, muted, .5f);
    key(CONTROL(4), NULL, special, ink, .5f);
    key(CONTROL(5), tr("Done"), special, ink, .52f);
    #undef CONTROL
    const int cy = y + KEY_H / 2;
    const u32 arrow = shifted ? background : ink;
    int cx = (control_x[1] + control_x[2]) / 2;
    C2D_DrawTriangle(cx - 9, cy, arrow, cx, cy - 9, arrow, cx + 9, cy, arrow, 0);
    box(cx - 4, cy, 8, 8, arrow);
    cx = (control_x[4] + control_x[5]) / 2;
    C2D_DrawTriangle(cx - 13, cy, ink, cx - 5, cy - 8, ink, cx - 5, cy + 8, ink, 0);
    box(cx - 5, cy - 8, 17, 16, ink);
    C2D_DrawLine(cx - 1, cy - 4, special, cx + 7, cy + 4, special, 2, 0);
    C2D_DrawLine(cx + 7, cy - 4, special, cx - 1, cy + 4, special, 2, 0);
}

static void keyboard_screen(void) {
    const char *text = search_editing ? search_input : active_chat.draft;
    rounded(4, 3, 238, 42, 9, surface);
    if (!*text) {
        bounded_label(13, 15, 220, search_editing ? search_hint() : reply_preview[0] ? tr("Reply") : tr("Message"), muted, .5f);
        box(12, 16, 1, 15, accent);
    } else {
        char lines[2][VIEW_DRAFT];
        unsigned count = 0;
        for (const char *rest = text; *rest; ++count)
            rest = wrap_line(lines[count % 2], rest, 219);
        if (count == 1) {
            label(12, 15, lines[0], ink, .5f);
            box(13 + (int)width(lines[0]), 16, 1, 15, accent);
        } else {
            label(12, 6, lines[count % 2], ink, .5f);
            const char *last = lines[(count + 1) % 2];
            label(12, 23, last, ink, .5f);
            box(13 + (int)width(last), 24, 1, 15, accent);
        }
    }
    rounded(246, 3, 70, 42, 12, accent);
    centered(246, 15, 70, search_editing ? tr("Find") : tr("Send"), background, .56f);
    for (int row = 0; row < 3; ++row) {
        const char *const *keys = keyboard_row(keyboard_page, shift, row);
        const int left = keyboard_left(keys);
        // Keep the accent marks distinct on the 320-pixel display.
        for (int column = 0; column < KEY_COLUMNS && keys[column]; ++column)
            key(left + column * 32, KEYBOARD_Y + row * KEY_H, 32, keys[column], surface, ink, .84f);
    }
    keyboard_controls();
}

static void video_slider(int left, int y, int width, unsigned value, unsigned max) {
    int filled = max ? (int)((uint64_t)value*width/max) : 0;
    if (filled > width) filled = width;
    rounded(left,y-2,width,5,2,muted);
    if (filled >= 4) rounded(left,y-2,filled,5,2,accent);
    C2D_DrawCircleSolid(left+filled,y,0,6,max ? accent : muted);
}

static void video_time(int x, unsigned ms) {
    char time[16];
    snprintf(time,sizeof time,"%02u:%02u",ms/60000,ms/1000%60);
    label(x,52,time,ink,menu_size(.50f));
}

static void video_panel(void) {
    VideoInfo v = link_video_info();
    bool loading = live.video_state == VIDEO_LOADING;
    bool retry = !loading && live.video_state > VIDEO_ENDED;
    bool save = live.media_flags & CAN_SAVE_PHOTO;
    char size[32] = "";
    if (loading) snprintf(size,sizeof size,"%u KiB",link_video_bytes()/1024);
    else if (v.width) snprintf(size,sizeof size,"%u x %u",v.width,v.height);
    bounded_label(14,6,190,tr("Video viewer"),ink,menu_size(.57f));
    centered(208,7,102,size,muted,menu_size(.46f));
    video_slider(16,42,288,v.position,v.duration);
    video_time(13,v.position);
    video_time(252,v.duration);
    if (retry) {
        rounded(76,79,168,42,18,action_fill);
        centered(76,89,168,tr("Retry"),0xffffffff,menu_size(.56f));
    } else {
        u32 color = loading ? muted : ink;
        for (int d=-1; d<=1; d+=2) {
            int x=160+d*78;
            C2D_DrawTriangle(x-7*d,89,color,x+8*d,100,color,x-7*d,111,color,0);
            box(x+9*d-1,89,3,22,color);
        }
        C2D_DrawCircleSolid(160,100,0,23,loading ? surface : action_fill);
        if (live.video_state == VIDEO_PLAYING) {
            rounded(152,90,6,20,2,0xffffffff);
            rounded(163,90,6,20,2,0xffffffff);
        } else {
            u32 play = loading ? muted : 0xffffffff;
            C2D_DrawTriangle(154,89,play,170,100,play,154,111,play,0);
        }
        if (!loading) {
            C2D_DrawCircleSolid(26,100,0,9,muted);
            C2D_DrawCircleSolid(26,100,0,7,background);
            box(15,89,9,10,background);
            C2D_DrawTriangle(16,92,muted,25,87,muted,25,97,muted,0);
            centered(263,90,54,"5 s",muted,menu_size(.45f));
        }
    }
    u32 speaker = v.sound && !v.muted && v.volume ? ink : muted;
    box(13,145,8,9,speaker);
    C2D_DrawTriangle(26,139,speaker,26,160,speaker,14,149,speaker,0);
    label(29,139,v.muted || !v.volume || !v.sound ? "x" : ")",speaker,.55f);
    video_slider(54,149,116,v.muted ? 0 : v.volume,100);
    rounded(192,133,116,32,8,selected_row);
    centered(192,139,116,tr(video_fill ? "Fit" : "Fill"),ink,menu_size(.51f));
    const char *status = live.status;
    if (!*status && !loading) {
        if (live.video_state == VIDEO_ENDED) status = "Replay";
        else if (v.buffering) status = "Buffering...";
        else if (v.mode == VIDEO_AUDIO) status = "Audio only";
        else if (v.mode == VIDEO_KEYS) status = "Keyframes only";
        else if (live.video_state == VIDEO_PAUSED) status = "Play";
    }
    centered(7,170,306,tr(status),muted,menu_size(.46f));
    rounded(10,194,146,38,8,save ? action_fill : surface);
    rounded(164,194,146,38,8,selected_row);
    centered(10,202,146,tr("Save to SD"),save ? 0xffffffff : muted,menu_size(.55f));
    centered(164,202,146,tr("Close"),ink,menu_size(.55f));
}

static uint32_t video_input(uint32_t keys, int x, int y) {
    bool touch = keys & KEY_TOUCH;
    bool footer = touch && y>=194 && y<232;
    if ((keys & (KEY_Y|KEY_B)) || (footer && x>=164)) return 0x80000;
    if ((live.media_flags & CAN_SAVE_PHOTO) && ((keys & KEY_X) || (footer && x<156))) return 0x4000000;
    if (live.video_state == VIDEO_LOADING) return 0;
    bool row = touch && y>=75 && y<126;
    bool retry = live.video_state > VIDEO_ENDED;
    if ((keys & KEY_A) || (row && (retry ? x>=76 && x<244 : x>=126 && x<194))) return 0x20000000;
    if (retry) return 0;
    VideoInfo v = link_video_info();
    bool volume = touch && y>=130 && y<169;
    if ((keys & KEY_R) || (volume && x>=192)) {
        video_fill = !video_fill;
        top_dirty = true;
    } else if ((keys & KEY_SELECT) || (volume && x<44)) {
        link_video_volume(v.volume,!v.muted);
    } else if (volume || (keys & (KEY_UP|KEY_DOWN))) {
        int level = volume ? (x-54)*100/116 : (int)v.volume + (keys & KEY_UP ? 10 : -10);
        link_video_volume(level>0 ? level : 0,false);
    } else if (v.duration) {
        unsigned ms;
        if (touch && y>=28 && y<66) ms = x<=16 ? 0 : (unsigned)((uint64_t)(x-16)*v.duration/288);
        else if ((keys & KEY_L) || (row && x<52)) ms = 0;
        else if ((keys & KEY_LEFT) || (row && x<126)) ms = v.position>5000 ? v.position-5000 : 0;
        else if ((keys & KEY_RIGHT) || (row && x>=194)) ms = v.position+5000;
        else return 0;
        link_video_seek(ms);
        if (live.video_state == VIDEO_ENDED) return 0x20000000;
    } else return 0;
    return 2048;
}

static const char *notification_mode(unsigned flags) {
    switch (flags & ALERT_MODE) {
        case ALERT_OPEN: return tr("While open");
        case ALERT_CLOSED: return tr("With the lid closed");
        default: return tr("Off");
    }
}

static bool notification_available(int row, unsigned flags) {
    unsigned services = lid_services();
    if (row == 0) return services & (ALERT_LED|ALERT_NEWS);
    if (row == 1) return services & ALERT_NEWS;
    if (row == 2) return services & ALERT_LED;
    return (flags & services & ALERT_NEWS) != 0;
}

static const unsigned notification_bits[] = {ALERT_MODE, ALERT_NEWS, ALERT_LED, ALERT_TEXT};

static void notification_panel(void) {
    unsigned flags = lid_settings();
    const char *labels[] = {"Notifications","HOME Menu","Notification LED","Show message text"};
    for (int i=0; i<4; ++i) {
        int y=36+i*38;
        bool available = notification_available(i,flags);
        const char *value = i ? tr(flags & notification_bits[i] ? "Yes" : "No") : notification_mode(flags);
        rounded(10,y,300,34,7,i==notification_focus ? selected_row : surface);
        if (i==notification_focus) box(10,y+5,3,24,accent);
        bounded_label(18,y+7,132,tr(labels[i]),available ? ink : muted,menu_size(.49f));
        centered(152,y+7,154,available ? value : "-",available ? accent : muted,menu_size(.50f));
    }
    const char *note = (flags & ALERT_MODE)==ALERT_CLOSED ? "Keeps Wi-Fi on. Uses more battery." :
                       "Delivery pauses at HOME.";
    centered(6,191,308,settings_error ? settings_error : tr(note),muted,menu_size(.46f));
    if ((flags & ALERT_MODE)==ALERT_CLOSED) centered(6,212,308,tr("Delivery pauses at HOME."),muted,menu_size(.46f));
}

static uint32_t notification_input(uint32_t keys, int x, int y) {
    bool touch=keys & KEY_TOUCH;
    if ((keys & KEY_B) || (touch && y<30)) {
        notifications_open=false;
        settings_error=NULL;
        return 2048;
    }
    if (keys & (KEY_UP|KEY_DOWN)) {
        notification_focus=(notification_focus+(keys & KEY_UP ? 3 : 1))%4;
        return 2048;
    }
    if (touch && y>=36 && y<188) notification_focus=(y-36)/38;
    else if (!(keys & (KEY_LEFT|KEY_RIGHT|KEY_A))) return 0;
    unsigned flags=lid_settings();
    if (!notification_available(notification_focus,flags)) return 2048;
    if (notification_focus==0) {
        unsigned choices = (lid_services() & ALERT_CLOSED) ? 3 : 2;
        unsigned mode = ((flags & ALERT_MODE) + ((keys & KEY_LEFT) ? choices-1 : 1))%choices;
        flags = (flags & ~ALERT_MODE) | mode;
        if (mode && !(flags & lid_services() & (ALERT_NEWS|ALERT_LED))) flags |= lid_services() & (ALERT_NEWS|ALERT_LED);
    } else {
        flags ^= notification_bits[notification_focus];
        if (!(flags & ALERT_NEWS)) flags &= ~ALERT_TEXT;
        if (!(flags & lid_services() & (ALERT_NEWS|ALERT_LED))) flags &= ~ALERT_MODE;
    }
    settings_error = lid_save_alerts(flags) ? NULL : tr("Could not save notifications");
    return 2048;
}

static void lower_screen(void) {
    if (!editing && (search_menu || (live.active_group & RESULTS_OPEN))) { search_screen(); return; }
    if(live.attachment){attachment_screen();return;}
    if (live.active_group & 4) {
        if (live.video_state) { video_panel(); return; }
        label(12, 8, tr("Photo viewer"), ink, .70f);
        if (viewer_ready && live.status[0]) bounded_label(12, 40, 296, tr(live.status), muted, .47f);
        rounded(10, 190, 104, 40, 10, tint);
        label(33, 200, tr("Close"), ink, .56f);
        if (live.media_flags & CAN_SAVE_PHOTO) {
            button(174,190,136,tr("Save to SD"),true);
        }
        return;
    }
    if (settings_open) {
        box(0, 0, 320, 30, header);
        bounded_label(12, 5, 66, tr("Back"), light_theme ? header_ink : muted, .53f);
        centered(78, 2, 164, tr(notifications_open ? "Notifications" : "Settings"), header_ink, menu_size(.64f));
        if (notifications_open) { notification_panel(); return; }
        const char *names[] = {tr("Language"), tr("Keyboard"), tr("Theme"), tr("Notifications"), tr("Font size")};
        const char *values[] = {language_name(), system_keyboard ? tr("3DS system") : "Whats3DS",
                                light_theme ? tr("Light") : tr("Dark"),
                                notification_mode(lid_settings()),
                                font_level == FONT_EXTRA ? tr("Extra large") : font_level == FONT_LARGE ? tr("Large") : tr("Default")};
        for (int i=0; i<SETTING_COUNT; i++) {
            int y = SETTING_Y + i*SETTING_STEP;
            rounded(10, y, 300, SETTING_HEIGHT, 6, i == setting_focus ? selected_row : surface);
            if (i == setting_focus) box(10, y+3, 3, SETTING_HEIGHT-6, accent);
            const int baseline = y + 3 - font_level;
            bounded_label(17, baseline, 103, names[i], ink, menu_size(.52f));
            label(122, baseline, "<", accent, .52f);
            centered(137, baseline, 148, values[i], ink, menu_size(.52f));
            label(289, baseline, ">", accent, .52f);
        }
        const char *prompt = confirm_unlink ? tr("Remove this device from WhatsApp?") :
            settings_error ? settings_error : tr("Linked device");
        bounded_label(16, 150, 288, prompt, ink, menu_size(.49f));
        if (unlinking) {
            bounded_label(16, 173, 288, tr("Unlinking device..."), muted, .50f);
        } else {
            rounded(10, UNLINK_Y, 174, UNLINK_HEIGHT, 7, danger);
            centered(10, UNLINK_Y+4, 174, confirm_unlink ? tr("Confirm unlink") : tr("Unlink device"), ink, menu_size(.54f));
            if (confirm_unlink) {
                rounded(190, UNLINK_Y, 120, UNLINK_HEIGHT, 7, surface);
                centered(190, UNLINK_Y+4, 120, tr("Cancel"), ink, .54f);
            }
        }
        char version[290];
        snprintf(version, sizeof version, "%s %s  -  %s", tr("Version"), live.version, tr("Made By Kayk Caputo"));
        bounded_label(12, 200, live.can_update ? 205 : 296, version, ink, .50f);
        bounded_label(12, 218, live.can_update ? 205 : 296, tr(live.update_status), muted, .47f);
        if (live.can_update) {
            rounded(222, 201, 88, 35, 10, tint);
            centered(222, 209, 88, tr("Update"), ink, .55f);
        }
        return;
    }
    if (editing) {
        keyboard_screen();
        return;
    }
    box(0, 0, 320, ROW_Y - 1, header);
    label(9, 2, "Whats3DS", header_action, .74f);
    if (live.messages) draw_star(196, 16, header_ink);
    rounded(217, 4, 62, 23, 11, light_theme ? C2D_Color32(0,108,89,255) : background);
    draw_search_icon(245, 14, header_ink, light_theme ? C2D_Color32(0,108,89,255) : background);
    for (int i = 0; i < 3; ++i) box(299, 8 + 7 * i, 3, 3, header_ink);
    if (search_query[0]) {
        char query[LIMIT + 1];
        snprintf(query, sizeof query, "%s", search_query);
        ellipsize(query, sizeof query, 216);
        label(12, TABS_Y + 3, query, header_ink, .50f);
        rounded(250, TABS_Y + 1, 65, 21, 8, tint);
        centered(250, TABS_Y + 4, 65, tr("Clear"), light_theme ? accent : ink, .47f);
    } else {
        const char *tabs[FILTER_COUNT] = {tr("All"), tr("Unread"), tr("Groups"), tr("Archived")};
        const int w = filter_width();
        for (int i = 0; i < FILTER_COUNT; ++i) {
            const bool active = i == live.filter;
            centered(i * w, TABS_Y + 3, w, tabs[i], active ? header_action : tab_inactive, menu_size(.48f));
            if (active) box(i * w + 6, ROW_Y - 4, w - 12, 3, header_action);
        }
        if (live.media_flags & AUDIO_AVAILABLE) {
            const char *action = (live.media_flags & AUDIO_LOADING) ? tr("Loading") :
                (live.media_flags & AUDIO_PLAYING) ? tr("Pause") : tr("Play");
            rounded(258, TABS_Y + 1, 60, 20, 9, tint);
            centered(258, TABS_Y + 4, 60, action, light_theme ? accent : ink, .46f);
        }
    }
    if (light_theme) box(0, ROW_Y, 320, BAR_Y - ROW_Y, surface);
    if (!live.count) {
        const char *empty = search_query[0] ? tr("No matching contacts") :
            live.filter == FILTER_UNREAD ? tr("No unread chats") :
            live.filter == FILTER_GROUPS ? tr("No group chats") :
            live.filter == FILTER_ARCHIVED ? tr("No archived chats") : tr("No conversations");
        centered(10, ROW_Y + 58, 300, empty, muted, .55f);
    }
    for (int id = 0; id < live.count; ++id) {
        const LinkViewChat *c = &live.chats[id];
        const int y = ROW_Y + id * ROW_H;
        if (id == live.selected) {
            box(0, y, 320, ROW_H, selected_row);
            box(0, y, 3, ROW_H, accent);
        }
        avatar(id, 23, y + 18);
        char name[121];
        snprintf(name, sizeof name, "%s", chat_name(c->name));
        const float name_size = .58f + font_level * .035f;
        const float preview_size = .47f + font_level * .045f;
        ellipsize(name, sizeof name, 212 / (2 * name_size));
        label(44, y + 1 - font_level, name, ink, name_size);
        label(312 - (int)(width(c->stamp) * .88f), y + 3, c->stamp, c->unread ? accent : muted, .44f);
        int right = 312;
        if (c->unread) {
            char badge[4];
            if (c->unread >= 100) memcpy(badge, "99+", sizeof badge);
            else snprintf(badge, sizeof badge, "%u", (unsigned)c->unread);
            const int span = (int)(width(badge) * .88f), w = span + 10 < 17 ? 17 : span + 10;
            right -= w;
            rounded(right, y + 17, w, 16, 8, accent);
            label(right + (w - span) / 2, y + 18, badge, background, .44f);
            right -= 4;
        }
        if (c->group & 2) {
            right -= 11;
            box(right, y + 19, 9, 2, muted);
            box(right + 2, y + 21, 5, 5, muted);
            box(right, y + 26, 9, 2, muted);
            box(right + 4, y + 28, 1, 4, muted);
            right -= 4;
        }
        char preview[2 * VIEW_DRAFT + 1];
        const char *text = media_text(c->preview, preview, sizeof preview);
        if (text != preview) snprintf(preview, sizeof preview, "%s", text);
        ellipsize(preview, sizeof preview, (right - 46) / (2 * preview_size));
        label(44, y + 18, preview, muted, preview_size);
        if (id != live.selected) box(44, y + ROW_H - 1, 268, 1, divider);
    }
    box(0, BAR_Y, 320, 240 - BAR_Y, light_theme ? background : header);
    rounded(4, BAR_Y + 4, 266, 33, 16, light_theme ? surface : background);
    const u32 field = light_theme ? surface : background;
    const float gy = BAR_Y + 20;
    if (live.active_name[0]) {
        C2D_DrawCircleSolid(21,gy,0,9,muted);
        C2D_DrawCircleSolid(21,gy,0,7,field);
        C2D_DrawCircleSolid(18,gy-2,0,1,muted);
        C2D_DrawCircleSolid(24,gy-2,0,1,muted);
        C2D_DrawLine(18,gy+3,muted,24,gy+3,muted,1.4f,0);
        label(207,BAR_Y+12,tr("SD"),muted,.50f);
        rounded(239,BAR_Y+14,20,14,3,muted);
        box(245,BAR_Y+11,8,4,muted);
        C2D_DrawCircleSolid(249,gy+1,0,4,field);
    }
    const char *shown = active_chat.draft;
    while (width(shown) > 157) {
        size_t length;
        emoji_token(shown, &length);
        shown += length;
    }
    bounded_label(38, BAR_Y + 12, 157, *shown ? shown : tr("Message"), *shown ? ink : muted, .5f);
    C2D_DrawCircleSolid(295,gy,0,17,action_fill);
    const u32 icon = light_theme ? surface : ink;
    if (active_chat.draft[strspn(active_chat.draft," ")]) {
        C2D_DrawTriangle(288,gy-8,icon,305,gy,icon,288,gy+8,icon,0);
        C2D_DrawTriangle(287,gy-2,action_fill,296,gy,action_fill,287,gy+2,action_fill,0);
    } else {
        rounded(291,BAR_Y+9,8,14,4,icon);
        C2D_DrawLine(288,gy-2,icon,288,gy+4,icon,1.6f,0);
        C2D_DrawLine(302,gy-2,icon,302,gy+4,icon,1.6f,0);
        C2D_DrawLine(288,gy+4,icon,302,gy+4,icon,1.6f,0);
        C2D_DrawLine(295,gy+4,icon,295,gy+10,icon,1.6f,0);
    }
}

static char *input_text(void) {
    if (search_editing) return search_input;
    return active_chat.draft;
}

static void append(const char *key) {
    if (keyboard_append(input_text(), key)) {
        if (keyboard_page == ACCENTS) keyboard_page = LETTERS;
        shift = keyboard_page == LETTERS && !search_editing && keyboard_sentence_start(input_text());
    }
}

static void post(void) {
    if (search_editing) {
        search_submit = true;
        editing = false;
        return;
    }
    const char *draft = active_chat.draft;
    if (draft[strspn(draft, " ")]) {
        live_post = true;
        editing = false;
    }
}

static void open_keyboard(void) {
    editing = true;
    shift = !search_editing && keyboard_sentence_start(active_chat.draft);
    keyboard_page = LETTERS;
}

static uint32_t start_search(bool messages) {
    message_search=messages;
    search_menu=false;
    memcpy(search_input,messages ? message_query : search_query,sizeof search_input);
    search_editing=true;
    open_keyboard();
    return 512;
}

static uint32_t finish_keyboard(void) {
    editing = false;
    if (reply_preview[0]) {
        reply_preview[0] = 0;
        top_dirty = true;
    }
    if (search_editing) {
        search_editing = false;
        if (!search_submit) return 0x8000;
        if (message_search) {
            memcpy(message_query,search_input,sizeof message_query);
            memcpy(composed,search_input,sizeof composed);
            return SEARCH_MESSAGES;
        }
        memcpy(search_query, search_input, sizeof search_query);
        memcpy(composed, search_query, sizeof composed);
        return 0x4000;
    }
    memcpy(composed, active_chat.draft, sizeof composed);
    return live_post ? 16 : 1024;
}

bool link_ui_use_system_keyboard(void) { return system_keyboard; }

// The applet counts UTF-16 units, but the draft and search buffers hold UTF-8.
static SwkbdCallbackResult check_input_size(void *user, const char **message,
                                           const char *text, size_t length) {
    (void)user;
    (void)length;
    if (strlen(text) <= LIMIT) return SWKBD_CALLBACK_OK;
    *message = tr("Text too long. Please shorten it.");
    return SWKBD_CALLBACK_CONTINUE;
}

uint32_t link_ui_run_system_keyboard(void) {
    SwkbdState keyboard;
    static char result[4 * LIMIT + 1];
    result[0] = 0;
    swkbdInit(&keyboard, SWKBD_TYPE_NORMAL, 2, LIMIT);
    swkbdSetValidation(&keyboard, SWKBD_ANYTHING, SWKBD_FILTER_CALLBACK, 0);
    swkbdSetFilterCallback(&keyboard, check_input_size, NULL);
    swkbdSetInitialText(&keyboard, input_text());
    swkbdSetHintText(&keyboard, search_editing ? search_hint() : reply_preview[0] ? reply_preview : tr("Message"));
    swkbdSetButton(&keyboard, SWKBD_BUTTON_LEFT, tr("Cancel"), false);
    swkbdSetButton(&keyboard, SWKBD_BUTTON_RIGHT, search_editing ? tr("Find") : reply_preview[0] ? tr("Send") : tr("Done"), true);
    SwkbdButton button = swkbdInputText(&keyboard, result, sizeof result);
    live_post = search_submit = false;
    if (button == SWKBD_BUTTON_CONFIRM) {
        if (strlen(result) > LIMIT) return 2048;
        strcpy(input_text(), result);
        search_submit = search_editing;
        live_post = reply_preview[0] && result[strspn(result, " ")];
    } else if (button == SWKBD_BUTTON_NONE && swkbdGetResult(&keyboard) < 0) {
        // Keep the local editor open when the applet couldn't start.
        return 2048;
    }
    return finish_keyboard();
}

static void press_key(int x, int y, int w) {
    pressed.x = x; pressed.y = y; pressed.w = w; pressed.h = KEY_H;
}

static void tap(int x, int y) {
    if (y < 46 && x >= 246) {
        post();
        return;
    }
    if (y < KEYBOARD_Y) return;
    const int row = (y - KEYBOARD_Y) / KEY_H;
    if (row < 3) {
        const char *const *keys = keyboard_row(keyboard_page, shift, row);
        const int left = keyboard_left(keys);
        if (x >= left && x < 320 - left) {
            press_key(left + (x - left) / 32 * 32, KEYBOARD_Y + row * KEY_H, 32);
            append(keys[(x - left) / 32]);
        }
        return;
    }
    int control = 0;
    while (control < 5 && x >= control_x[control + 1]) ++control;
    press_key(control_x[control], KEYBOARD_Y + 3 * KEY_H, control_x[control + 1] - control_x[control]);
    switch (control) {
    case 0:
        keyboard_page = keyboard_page == SYMBOLS ? LETTERS : SYMBOLS;
        shift = false;
        break;
    case 1:
        if (keyboard_page == SYMBOLS) keyboard_page = LETTERS;
        shift = !shift;
        break;
    case 2:
        keyboard_page = keyboard_page == ACCENTS ? LETTERS : ACCENTS;
        break;
    case 3:
        append(" ");
        break;
    case 4:
        emoji_backspace(input_text());
        break;
    default:
        if (search_editing) search_submit = true;
        editing = false;
    }
}

bool link_ui_release(void) {
    if (!pressed.w) return false;
    pressed.w = 0;
    bottom_dirty = true;
    return true;
}

bool link_ui_deleting(int x, int y) {
    return editing && y >= KEYBOARD_Y + 3 * KEY_H && x >= control_x[4] && x < control_x[5];
}

void link_ui_invalidate(void) { top_dirty = bottom_dirty = true; }

bool link_ui_prepare(void) {
    if (!C3D_Init(C3D_DEFAULT_CMDBUF_SIZE)) {
        link_diagnostic("Graphics: C3D initialization failed; linear free=%zu\n", linearSpaceFree());
        return false;
    }
    if (!C2D_Init(1536)) {
        link_diagnostic("Graphics: C2D initialization failed; linear free=%zu\n", linearSpaceFree());
        C3D_Fini();
        return false;
    }
    C2D_Prepare();
    live_top=C2D_CreateScreenTarget(GFX_TOP,GFX_LEFT);
    live_bottom=C2D_CreateScreenTarget(GFX_BOTTOM,GFX_LEFT);
    textbuf=C2D_TextBufNew(TEXT_GLYPHS);
    if (!live_top || !live_bottom || !textbuf) {
        link_diagnostic("Graphics: allocation failed: targets=%d/%d, text=%d\n",
                        live_top != NULL, live_bottom != NULL, textbuf != NULL);
        if (textbuf) C2D_TextBufDelete(textbuf);
        C2D_Fini(); C3D_Fini(); return false;
    }
    prepare_corners();
    forget_text();
    link_ui_invalidate();
    pressed.w=0;
    apply_theme(load_light_theme());
    ui_open=true; editing=false; live_post=false; reply_preview[0]=0;
    text_page=0; text_more=false;
    font_level=font_load();
    reflow=false;
    page_offset=0;
    system_keyboard=keyboard_load_system();
    settings_error=NULL;
    notifications_open=settings_open=confirm_unlink=unlinking=search_editing=search_submit=false;
    search_menu=false; message_query[0]=0;
    search_query[0]=search_input[0]=0; composed[0]=0; live_busy=false; photos_pending=false;
    return true;
}

static bool chat_textures;

static void release_chat_textures(void) {
    emoji_close();
    for (int i=0;i<VIEW_ROWS+1;i++) {
        if (avatar_ready[i]) C3D_TexDelete(&avatar_tex[i]);
        avatar_ready[i]=false;
    }
    for (int i=0;i<VIEW_PREVIEW_SLOTS;i++) {
        if (media_ready[i]) C3D_TexDelete(&media_tex[i]);
        media_ready[i]=false;
    }
    chat_textures=false;
}

static void load_chat_textures(void) {
    chat_textures=true;
    memset(live_avatars,0,sizeof live_avatars);
    for (int i=0;i<VIEW_ROWS+1;i++) {
        avatar_ready[i]=C3D_TexInit(&avatar_tex[i],64,64,GPU_RGBA8);
        if (avatar_ready[i]) C3D_TexSetFilter(&avatar_tex[i],GPU_LINEAR,GPU_LINEAR);
    }
    emoji_open();
    memset(live_media,0,sizeof live_media);
    for (int i=0;i<VIEW_PREVIEW_SLOTS;i++) {
        media_ready[i]=C3D_TexInit(&media_tex[i],64,64,GPU_RGBA8);
        if(media_ready[i]) C3D_TexSetFilter(&media_tex[i],GPU_LINEAR,GPU_LINEAR);
    }
}

void link_ui_start(void) {
    load_chat_textures();
    gfxSetScreenFormat(GFX_TOP, GSP_BGR8_OES);
    gfxSetScreenFormat(GFX_BOTTOM, GSP_BGR8_OES);
    gfxSetDoubleBuffering(GFX_TOP, true);
    gfxSetDoubleBuffering(GFX_BOTTOM, true);
}
void link_ui_close(void) {
    if (!ui_open) return;
    C3D_FrameSync();
    release_chat_textures();
    if (viewer_ready) { C3D_TexDelete(&viewer_texture); viewer_ready=false; }
    free(viewer_pixels); viewer_pixels=NULL; viewer_update=viewer_failed=false;
    C2D_TextBufDelete(textbuf);
    C2D_Fini(); C3D_Fini(); ui_open=false;
}
bool link_ui_list_open(void) {
    return !search_menu && !(live.active_group & (RESULTS_OPEN | 4)) && !live.attachment && !settings_open && !editing;
}
bool link_ui_scrollable(int y) { return link_ui_list_open() && y>=ROW_Y && y<BAR_Y; }
bool link_ui_audio_shortcut(void) {
    return !search_menu && !(live.active_group & RESULTS_OPEN) && !live.attachment && !(live.active_group & 6) && !settings_open && !editing &&
           (live.media_flags & AUDIO_AVAILABLE);
}
static uint32_t handle_input(uint32_t keys,int x,int y) {
    if (keys & KEY_START) return 32;
    if (!editing && (search_menu || (live.active_group & RESULTS_OPEN))) {
        bool touch=keys & KEY_TOUCH;
        if ((keys & KEY_B) || (touch && y<37 && x<75)) {
            if (!search_menu) return SEARCH_CLOSE;
            search_menu=false;
            return 2048;
        }
        if (search_menu) {
            if ((keys & KEY_A) || (touch && y>=52 && y<96)) return start_search(true);
            if (touch && y>=104 && y<148) return start_search(false);
            return 0;
        }
        if (touch && y<37 && x>=240) return start_search(true);
        if ((live.active_group & RESULTS_PREV) && ((keys & KEY_L) || (touch && y>=194 && x<155))) return SEARCH_PREV;
        if ((live.active_group & RESULTS_NEXT) && ((keys & KEY_R) || (touch && y>=194 && x>=166))) return SEARCH_NEXT;
        if (touch && x>=9 && x<311 && y>=RESULT_Y && (y-RESULT_Y)/RESULT_H<live.count)
            return SEARCH_HIT+(y-RESULT_Y)/RESULT_H;
        return 0;
    }
    if (live.attachment) return attachment_input(keys,x,y);
    if (live.active_group & 4) {
        if (live.video_state) return video_input(keys,x,y);
        bool close_touch=(keys & KEY_TOUCH) && x>=10 && x<114 && y>=190 && y<230;
        if ((live.media_flags & CAN_SAVE_PHOTO) && ((keys & KEY_A) ||
            ((keys & KEY_TOUCH) && x>=174 && y>=190 && y<234))) return 0x4000000;
        return close_touch || (keys & (KEY_Y | KEY_B)) ? 0x80000 : 0;
    }
    if (live.active_group & 2) return (keys & (KEY_Y | KEY_B)) ? 0x80000 : 0;
    if ((keys & KEY_R) && link_ui_audio_shortcut()) return 0x2000000;
    if (!editing && !settings_open && (keys & KEY_Y)) {
        if (link_ui_audio_shortcut() && !(live.media_flags & AUDIO_MODIFIER)) return 0;
        return 0x80000;
    }
    if (!editing && !settings_open && (keys & KEY_SELECT)) return 0x100000;
    if (settings_open) {
        if (notifications_open) return notification_input(keys,x,y);
        if ((keys & KEY_B) || ((keys & KEY_TOUCH) && y<30 && x<90)) {
            if (confirm_unlink) confirm_unlink=false;
            else settings_open=false;
            return 2048;
        }
        int setting = -1;
        if ((keys & KEY_TOUCH) && x >= 10 && x < 310 && y >= SETTING_Y && (y - SETTING_Y) % SETTING_STEP < SETTING_HEIGHT)
            setting = (y - SETTING_Y) / SETTING_STEP;
        if (!unlinking && !confirm_unlink && (keys & (KEY_UP | KEY_DOWN))) {
            setting_focus = (setting_focus + SETTING_COUNT + ((keys & KEY_UP) ? -1 : 1)) % SETTING_COUNT;
            return 2048;
        }
        if (keys & (KEY_LEFT | KEY_RIGHT | KEY_A)) setting = setting_focus;
        if (setting >= 0 && setting < SETTING_COUNT) setting_focus = setting;
        bool previous = (keys & KEY_LEFT) || ((keys & KEY_TOUCH) && x >= 112 && x < 146);
        if (!unlinking && !confirm_unlink && setting == 0) {
            settings_error = language_step(previous ? -1 : 1) ? NULL : tr("Could not save language");
            return 2048;
        }
        if (!unlinking && !confirm_unlink && setting == 1) {
            if (keyboard_save_system(!system_keyboard)) {
                system_keyboard = !system_keyboard;
                settings_error = NULL;
            } else settings_error = tr("Could not save keyboard");
            return 2048;
        }
        if (!unlinking && !confirm_unlink && setting == 2) {
            if (save_theme(!light_theme)) {
                apply_theme(!light_theme);
                settings_error = NULL;
            } else settings_error = tr("Could not save theme");
            return 2048;
        }
        if (!unlinking && !confirm_unlink && setting == 3) {
            notifications_open=true;
            notification_focus=0;
            settings_error=NULL;
            return 2048;
        }
        if (!unlinking && !confirm_unlink && setting == 4) {
            int next = (font_level + FONT_COUNT + (previous ? -1 : 1)) % FONT_COUNT;
            if (font_save(next)) {
                font_level = next;
                settings_error = NULL;
                reflow = top_dirty = true;
            } else settings_error = tr("Could not save font size");
            return 2048;
        }
        if (live.can_update && !unlinking && !confirm_unlink && (keys & KEY_TOUCH) &&
            x>=222 && y>=201 && y<236) return 0x200000;
        if (!unlinking && (keys & KEY_TOUCH) && y>=UNLINK_Y && y<UNLINK_Y+UNLINK_HEIGHT) {
            if (x>=10 && x<184) {
                if (confirm_unlink) {
                    confirm_unlink=false;
                    unlinking=true;
                    return 0x40000;
                }
                confirm_unlink=true;
                return 2048;
            }
            if (confirm_unlink && x>=190 && x<310) {
                confirm_unlink=false;
                return 2048;
            }
        }
        return 0;
    }
    if (editing) {
        live_post=search_submit=false;
        if (keys & KEY_B) editing=false;
        else if (keys & KEY_X) emoji_backspace(input_text());
        else if (keys & KEY_TOUCH) tap(x,y);
        else if (keys & KEY_A) post();
        if (!editing) return finish_keyboard();
        return keys ? 2048 : 0;
    }
    if ((keys & KEY_TOUCH) && y<TABS_Y && x>=282) {
        setting_focus=0;
        settings_open=true;
        return 2048;
    }
    if ((keys & KEY_TOUCH) && y<TABS_Y && x>=214) {
        if (!live.active_name[0]) return start_search(false);
        message_query[0]=0;
        search_menu=true;
        return 2048;
    }
    if ((keys & KEY_TOUCH) && y < TABS_Y && x >= 178 && x < 214 && live.messages)
        return 0x8000000;
    if ((keys & KEY_TOUCH) && search_query[0] && y>=TABS_Y && y<ROW_Y && x>=246) {
        search_query[0]=composed[0]=0;
        return 0x4000;
    }
    if (live.active_name[0] && (keys & KEY_TOUCH) && y>=BAR_Y) {
        if (x<37) {
            size_t length=0;
            const int smiles=emoji_match("\xf0\x9f\x98\x80",&length);
            emoji_start=smiles<0?0:(unsigned)smiles;
            emoji_page=0;
            return ATTACH_ACTION|1;
        }
        if (x>=233 && x<268) return ATTACH_ACTION|3;
        if (x>=200 && x<233) return ATTACH_ACTION|2;
        if (x>=272) {
            if (!active_chat.draft[strspn(active_chat.draft," ")]) return ATTACH_ACTION|4;
            memcpy(composed,active_chat.draft,sizeof composed);
            return 16;
        }
    }
    if ((keys & KEY_DRIGHT) && !(keys & KEY_L) && live.active_name[0] && live.messages) {
        const LinkViewMessage *m = &live.history[live.messages-1];
        const char *author = (m->mine & 1) ? tr("You") : m->sender[0] ? m->sender : live.active_name;
        char localized[VIEW_BODY_BYTES + 120];
        snprintf(reply_preview, sizeof reply_preview, "%s %s  %s", tr("Reply to"), author,
                 media_text(m->body, localized, sizeof localized));
        ellipsize(reply_preview, sizeof reply_preview, 378 / .92f);
        top_dirty = true;
        open_keyboard();
        return REPLY_ACTION;
    }
    if (live.active_name[0] && ((keys & KEY_A) || ((keys & KEY_TOUCH) && y>=BAR_Y))) {
        open_keyboard(); return 512;
    }
    if (keys & KEY_TOUCH) {
        if (y>=ROW_Y && y<BAR_Y) return 0x10000 | ((y-ROW_Y)/ROW_H);
        if (!search_query[0] && y>=TABS_Y && y<ROW_Y) {
            if (x>=4*filter_width()) return 0x2000000;
            return 0x20000 | (x / filter_width());
        }
    }
    if (live.messages && (keys & KEY_UP)) {
        if (text_page && text_page != UINT32_MAX) {
            --text_page;
            return 2048;
        }
        if (live.text_flags & TEXT_EARLIER) return 0x400000;
    }
    if (live.messages && (keys & KEY_DOWN)) {
        if (text_more) {
            ++text_page;
            return 2048;
        }
        if (live.text_flags & TEXT_LATER) return 0x800000;
    }
    return ((keys&KEY_UP)?1:0)|((keys&KEY_DOWN)?2:0)|((keys&KEY_LEFT)?4:0)|
           ((keys&KEY_RIGHT)?8:0)|((keys&KEY_X)?256:0);
}
uint32_t link_ui_input(uint32_t keys,int x,int y) {
    const bool was_light=light_theme;
    const unsigned was_page=text_page;
    const char *was_language=language_name();
    const uint32_t action=handle_input(keys,x,y);
    if (action) bottom_dirty=true;
    if (light_theme!=was_light || text_page!=was_page || language_name()!=was_language) top_dirty=true;
    return action;
}
size_t link_ui_draft(char *out,size_t size) {
    size_t n=strlen(composed);
    if (n>=size) n=size-1;
    memcpy(out,composed,n); out[n]=0; return n;
}
void link_ui_draw(const LinkView *view,const uint8_t *photo) {
    char local_draft[LIMIT+1];
    if (editing) memcpy(local_draft,active_chat.draft,sizeof local_draft);
    if (memcmp(live.text_cursor, view->text_cursor, sizeof live.text_cursor)) {
        reflow = false;
        text_page = (view->text_flags & TEXT_FROM_END) ? UINT32_MAX : 0;
        text_more = false;
    }
    if (memcmp(live.history,view->history,sizeof live.history) || strcmp(live.status,view->status) ||
        strcmp(live.active_name,view->active_name) || live.active_group!=view->active_group ||
        live.video_state!=view->video_state || live.messages!=view->messages || live.online!=view->online || live.attachment!=view->attachment ||
        live.media_flags!=view->media_flags || live.audio_progress!=view->audio_progress ||
        live.text_flags!=view->text_flags || memcmp(live.text_cursor,view->text_cursor,sizeof live.text_cursor))
        top_dirty=true;
    if (live.attachment || view->attachment || settings_open || ((live.active_group | view->active_group) & 4) ||
        memcmp(live.chats,view->chats,sizeof live.chats) || strcmp(live.draft,view->draft) ||
        strcmp(live.active_name,view->active_name) || live.active_group!=view->active_group ||
        live.count!=view->count || live.selected!=view->selected || live.filter!=view->filter ||
        live.messages!=view->messages || live.media_flags!=view->media_flags)
        bottom_dirty=true;
    if (view->video_state && !viewer_ready) top_dirty=true;
    if (!view->video_state) video_fill = false;
    memcpy(&live,view,sizeof live);
    if (live.count>VIEW_ROWS || live.messages>VIEW_MESSAGES || live.filter>=FILTER_COUNT ||
        (live.selected!=255 && live.selected>=live.count)) return;
    // Never let malformed guest strings escape their fixed field.
    live.version[sizeof live.version-1]=live.update_status[sizeof live.update_status-1]=0;
    live.status[120]=live.draft[VIEW_DRAFT-1]=0;
    if (unlinking && !strncmp(live.status, "Could not unlink", 16))
        unlinking=false;
    live.active_name[120]=0;
    memset(&active_chat,0,sizeof active_chat);
    for (int i=0;i<live.count;i++) {
        live.chats[i].name[120]=live.chats[i].preview[120]=live.chats[i].stamp[5]=0;
    }
    if (live.active_name[0]) {
        Chat *chat=&active_chat;
        memcpy(chat->draft,editing ? local_draft : live.draft,sizeof chat->draft);
        chat->count=live.messages;
        for (int i=0;i<live.messages;i++) {
            live.history[i].body[VIEW_BODY_BYTES-1]=live.history[i].sender[VIEW_SENDER-1]=live.history[i].stamp[5]=0;
            live.history[i].quote_author[VIEW_SENDER-1]=live.history[i].quote_text[VIEW_QUOTE-1]=0;
            memcpy(chat->history[i].text,live.history[i].body,sizeof chat->history[i].text);
            memcpy(chat->history[i].sender,live.history[i].sender,sizeof chat->history[i].sender);
            memcpy(chat->history[i].stamp,live.history[i].stamp,sizeof chat->history[i].stamp);
            chat->history[i].mine=(live.history[i].mine & 1) != 0;
            chat->history[i].receipt=(live.history[i].mine >> 1) & 3;
            chat->history[i].media_kind=(live.history[i].mine >> 3) & 3;
            chat->history[i].preview_slot=(live.history[i].mine >> 5) & 3;
            chat->history[i].audio_active=(live.history[i].mine & 128) != 0;
        }
    }
    if (photo) {
        memcpy(pending_photos,photo,sizeof pending_photos);
        photos_pending=true;
    }
}
void link_ui_busy(bool busy) { live_busy=busy; top_dirty=true; }
bool link_ui_editing(void) { return editing; }
// Called only after FrameBegin has acquired the previous GPU queue. No
// waiting for VBlank or an in-flight transfer on the HID thread.
static void link_ui_upload(void) {
    if (!photos_pending) return;
    const uint8_t *photo=pending_photos;
    for (int i=0;i<VIEW_ROWS+1;i++) {
        uint8_t *old=live_avatars+i*VIEW_AVATAR_STRIDE;
        const uint8_t *next=photo+(i==VIEW_ROWS ? VIEW_ACTIVE_AVATAR_OFFSET : i*VIEW_AVATAR_STRIDE);
        if (!memcmp(old,next,VIEW_AVATAR_STRIDE)) continue;
        if (next[0] && avatar_ready[i]) {
            upload_pixels(&avatar_tex[i],next+1,40,true,false);
        }
        memcpy(old,next,VIEW_AVATAR_STRIDE);
        if (i==VIEW_ROWS) top_dirty=true;
        else bottom_dirty=true;
    }
    for (int i=0;i<VIEW_PREVIEW_SLOTS;i++) {
        uint8_t *old=live_media+i*VIEW_MEDIA_STRIDE;
        const uint8_t *next=photo+VIEW_AVATAR_SIZE+i*VIEW_MEDIA_STRIDE;
        if (!memcmp(old,next,VIEW_MEDIA_STRIDE)) continue;
        if (media_ready[i]) {
            if (next[0]==2) upload_pixels(&media_tex[i], next+1, VIEW_MEDIA_SIDE, false, true);
            else if (next[0]==1) upload_pixels(&media_tex[i], next+1, 40, false, false);
            else {
                memset(media_tex[i].data, 0, 64*64*4);
                C3D_TexFlush(&media_tex[i]);
            }
        }
        memcpy(old,next,VIEW_MEDIA_STRIDE);
        if (i<VIEW_MEDIA_SLOTS) top_dirty=true;
        if (i>=VIEW_MEDIA_SLOTS || live.attachment) bottom_dirty=true;
    }
    photos_pending=false;
}
void link_ui_set_viewer(uint16_t *pixels, uint32_t width, uint32_t height) {
    free(viewer_pixels);
    viewer_pixels=pixels;
    viewer_width=width;
    viewer_height=height;
    viewer_update=true;
}

static uint32_t texture_side(uint32_t size) {
    uint32_t side=8;
    while (side<size) side*=2;
    return side;
}

void link_ui_set_camera_frame(const uint16_t *pixels, uint32_t width, uint32_t height) {
    camera_pixels = pixels;
    camera_width = width;
    camera_height = height;
}

static void upload_viewer_image(const uint16_t *pixels, uint32_t source_width, uint32_t source_height) {
    uint32_t width = source_width, height = source_height;
    viewer_failed = false;
    if (!pixels) {
        if (viewer_ready) C3D_TexDelete(&viewer_texture);
        viewer_ready = false;
        return;
    }
    uint32_t tw, th;
    for (;;) {
        tw = texture_side(width);
        th = texture_side(height);
        if (viewer_ready && viewer_texture.width == tw && viewer_texture.height == th) break;
        if (viewer_ready) C3D_TexDelete(&viewer_texture);
        viewer_ready = C3D_TexInit(&viewer_texture, tw, th, GPU_RGB565);
        if (viewer_ready || (width <= 48 && height <= 48)) break;
        width = width > 1 ? width / 2 : 1;
        height = height > 1 ? height / 2 : 1;
    }
    viewer_failed = !viewer_ready;
    if (!viewer_ready) return;
    uint16_t *dst = viewer_texture.data;
    if (width == source_width && height == source_height) {
        for (uint32_t y = 0; y < height; ++y) {
            const uint16_t *row = pixels + y * width;
            for (uint32_t x = 0; x < width; ++x)
                dst[tiled_offset(x, y, tw) / 4] = row[x];
        }
    } else {
        for (uint32_t y = 0; y < height; ++y) {
            const uint16_t *row = pixels + (y * source_height / height) * source_width;
            for (uint32_t x = 0; x < width; ++x)
                dst[tiled_offset(x, y, tw) / 4] = row[x * source_width / width];
        }
    }
    viewer_sub = (Tex3DS_SubTexture){
        .width = width, .height = height, .left = 0, .top = 1,
        .right = (float)width / tw, .bottom = 1 - (float)height / th
    };
    C3D_TexSetFilter(&viewer_texture, GPU_LINEAR, GPU_LINEAR);
    C3D_TexFlush(&viewer_texture);
}

static void upload_viewer(void) {
    if (camera_pixels || viewer_update) link_ui_invalidate();
    if (camera_pixels && live.attachment == ATTACH_CAMERA) {
        upload_viewer_image(camera_pixels, camera_width, camera_height);
        // A camera frame supersedes a queued clear when both arrive together.
        free(viewer_pixels);
        viewer_pixels = NULL;
        viewer_update = false;
    } else if (viewer_update) {
        upload_viewer_image(viewer_pixels, viewer_width, viewer_height);
        free(viewer_pixels);
        viewer_pixels = NULL;
        viewer_update = false;
    }
    camera_pixels = NULL;
}
uint32_t link_ui_visible_media(void) { return visible_media; }
bool link_ui_redraw(void) {
    if (!C3D_FrameBegin(C3D_FRAME_NONBLOCK)) return false;
    if (live.video_state && chat_textures) release_chat_textures();
    upload_viewer();
    if (!live.video_state && !chat_textures) {
        load_chat_textures();
        photos_pending=true;
    }
    emoji_begin_frame();
    if (chat_textures) link_ui_upload();
    if (top_dirty) {
        C2D_TargetClear(live_top,background); C2D_SceneBegin(live_top); top_screen();
    }
    if (bottom_dirty) {
        C2D_TargetClear(live_bottom,background); C2D_SceneBegin(live_bottom); lower_screen();
    }
    top_dirty=bottom_dirty=false;
    emoji_end_frame();
    C3D_FrameEnd(0);
    return true;
}

int main(int argc, char **argv) {
    return link_mode(argc > 0 ? argv[0] : NULL);
}
