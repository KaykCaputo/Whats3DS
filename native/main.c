#include <3ds.h>
#include <citro2d.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "link/bridge.h"
#include "link/view.h"
#include "link/video.h"
#include "link/language.h"
#include "link/texture.h"
#include "link/emoji.h"
#include "link/keyboard.h"

enum {
    ACTIVE_CHAT = VIEW_ROWS,
    ROW_Y = 65,
    ROW_H = 43,
    BAR_Y = 195,
    KEYBOARD_Y = 52,
    KEY_H = 44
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
static const char *settings_error;
static bool system_keyboard;
static bool settings_open, confirm_unlink, unlinking;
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
static C2D_TextBuf textbuf, measurebuf;
static u32 background, surface, ink, muted, accent, tint;
static u32 selected_row, receipt_color, quote_color, quote_fill, sent_time, danger;
static u32 header, header_ink, header_action, tab_inactive, wallpaper, outgoing, action_fill;
static bool light_theme;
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
    background = light ? C2D_Color32(240,242,245,255) : C2D_Color32(16,26,34,255);
    surface = light ? C2D_Color32(255,255,255,255) : C2D_Color32(29,45,55,255);
    ink = light ? C2D_Color32(17,27,33,255) : C2D_Color32(237,245,244,255);
    muted = light ? C2D_Color32(84,101,111,255) : C2D_Color32(176,196,195,255);
    accent = light ? C2D_Color32(0,112,93,255) : C2D_Color32(111,222,173,255);
    tint = light ? C2D_Color32(211,241,231,255) : C2D_Color32(32,91,77,255);
    selected_row = light ? C2D_Color32(240,245,244,255) : C2D_Color32(46,62,69,255);
    receipt_color = light ? C2D_Color32(0,135,190,255) : C2D_Color32(104,209,250,255);
    quote_color = light ? accent : C2D_Color32(135,206,250,255);
    quote_fill = light ? C2D_Color32(211,242,195,255) : C2D_Color32(26,74,63,255);
    sent_time = light ? muted : C2D_Color32(195,212,209,255);
    header = light ? C2D_Color32(0,128,105,255) : surface;
    header_ink = light ? surface : ink;
    header_action = light ? surface : accent;
    tab_inactive = light ? C2D_Color32(195,230,223,255) : ink;
    wallpaper = light ? C2D_Color32(239,234,226,255) : background;
    outgoing = light ? C2D_Color32(225,255,199,255) : tint;
    action_fill = light ? C2D_Color32(0,168,132,255) : tint;
    danger = light ? C2D_Color32(255,216,215,255) : C2D_Color32(115,49,56,255);
}

static void box(int x, int y, int w, int h, u32 color) {
    C2D_DrawRectSolid(x, y, 0, w, h, color);
}

static void rounded(int x, int y, int w, int h, int r, u32 color) {
    box(x + r, y, w - 2 * r, h, color);
    box(x, y + r, w, h - 2 * r, color);
    C2D_DrawCircleSolid(x + r, y + r, 0, r, color);
    C2D_DrawCircleSolid(x + w - r, y + r, 0, r, color);
    C2D_DrawCircleSolid(x + r, y + h - r, 0, r, color);
    C2D_DrawCircleSolid(x + w - r, y + h - r, 0, r, color);
}

// Mixed text runs share measurement and rendering. Ordinary text is parsed
// once per run; the GPU atlas covers frequent emoji without a large font.
static float text_run(const char *s,C2D_TextBuf buf,float x,float y,float size,u32 color,bool draw) {
    C2D_Text text;
    C2D_TextParse(&text,buf,s);
    float w,h; C2D_TextGetDimensions(&text,size,size,&w,&h);
    if(draw) C2D_DrawText(&text,C2D_WithColor,x,y,0,size,size,color);
    return w;
}
static float mixed_text(const char *s,C2D_TextBuf buf,float x,float y,float size,u32 color,bool draw) {
    if(emoji_ready) {
        char run[160];size_t used=0;
        float start=x;
        while(*s) {
            size_t n;unsigned scalar=utf8_scalar(s,&n);
            int id=emoji_token(s,&n);
            if(id>=0) {
                if(used){run[used]=0;x+=text_run(run,buf,x,y,size,color,draw);used=0;}
                if(draw)emoji_draw(id,x,y+1,size*1.75f);
                x+=28*size;
                s+=n;
                continue;
            }
            // Unsupported joiners/variation selectors should not add tofu.
            if(scalar==0x200d || scalar==0xfe0f){s+=n;continue;}
            if(used+n>=sizeof run){run[used]=0;x+=text_run(run,buf,x,y,size,color,draw);used=0;}
            memcpy(run+used,s,n);used+=n;s+=n;
        }
        if(used){run[used]=0;x+=text_run(run,buf,x,y,size,color,draw);}
        return x-start;
    }
    return text_run(s,buf,x,y,size,color,draw);
}
static void label(int x, int y, const char *s, u32 color, float size) {
    mixed_text(s,textbuf,x,y,size,color,true);
}
static float width(const char *s) {
    C2D_TextBufClear(measurebuf);
    return mixed_text(s,measurebuf,0,0,.5f,0,false);
}

// Fit a UTF-8 prefix without reparsing every progressively shorter string.
static void fit_text(char *s, float max_width) {
    size_t n=strlen(s);
    if (!n || width(s)<=max_width) return;
    size_t lo=0,hi=n;
    while (lo<hi) {
        size_t mid=(lo+hi+1)/2, end=mid;
        while (end && ((unsigned char)s[end]&0xc0)==0x80) --end;
        char saved=s[end]; s[end]=0;
        bool fits=width(s)<=max_width;
        s[end]=saved;
        if (fits) lo=mid; else hi=mid-1;
    }
    while (lo && ((unsigned char)s[lo]&0xc0)==0x80) --lo;
    for (size_t start=0;start<lo;) {
        size_t length;
        emoji_token(s+start,&length);
        if (start+length>lo) lo=start;
        else start+=length;
    }
    s[lo]=0;
}

static const char *wrap_line(char *line, const char *s) {
    size_t available = strcspn(s, "\n");
    memcpy(line, s, available);
    line[available] = 0;
    fit_text(line, 270 / 1.1f);
    size_t n = strlen(line);
    if (!n && available) {
        emoji_token(s, &n);
        memcpy(line, s, n);
        line[n]=0;
    }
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

static void avatar(int id, int x, int y) {
    C2D_DrawCircleSolid(x,y,0,15,C2D_Color32(77,127,125,255));
    const uint8_t *photo=live_avatars+id*VIEW_AVATAR_STRIDE;
    if (photo[0] && avatar_ready[id]) {
        C2D_Image image={&avatar_tex[id],&avatar_sub};
        C2D_DrawImageAt(image,x-14,y-14,0,NULL,.7f,.7f);
    } else {
        char initial[5]={0};
        const char *name=id == ACTIVE_CHAT ? live.active_name : live.chats[id].name;
        if (!*name) initial[0]='?';
        else {
            size_t n=1;
            while (n<4 && ((unsigned char)name[n]&0xc0)==0x80) n++;
            memcpy(initial,name,n);
        }
        label(x-5,y-10,initial,C2D_Color32(255,255,255,255),.58f);
    }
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
    const char *credit = tr("Made By Kayk Caputo");
    const int right = 390 - (int)(width(credit) * .92f);
    char text[121];
    translate_status(text, sizeof text, status);
    fit_text(text, (right - 31) / .92f);
    box(0, 222, 400, 18, surface);
    if (*text) {
        C2D_DrawCircleSolid(12, 231, 0, 3, indicator);
        label(21, 223, text, muted, .46f);
    }
    label(right, 223, credit, muted, .46f);
}

static void draw_tick(float x, float y, u32 color) {
    C2D_DrawLine(x, y + 4, color, x + 3, y + 7, color, 1.4f, 0);
    C2D_DrawLine(x + 3, y + 7, color, x + 9, y, color, 1.4f, 0);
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
        if (viewer_ready) {
            C2D_Image image={&viewer_texture,&viewer_sub};
            float sx=400.0f/viewer_sub.width, sy=240.0f/viewer_sub.height;
            float scale=sx<sy?sx:sy;
            C2D_DrawImageAt(image,(400-viewer_sub.width*scale)/2,
                           (240-viewer_sub.height*scale)/2,0,NULL,scale,scale);
        } else {
            bounded_label(18,104,364,viewer_failed ? tr("Display memory unavailable") : tr(live.status),ink,.65f);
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
    char title[121]; snprintf(title,sizeof title,"%s",live.active_name);
    fit_text(title,345/1.3f);
    label(41, 4, title, header_ink, .65f);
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
            start = m->text + 7;
            while (*start == ' ') ++start;
        } else if (has_media && sticker) {
            start = "";
        } else if (voice_message) {
            start = "";
        }
        const bool show_sender = (live.active_group & 1) && !m->mine && m->sender[0];
        const LinkViewMessage *reply = &live.history[i];
        const bool quoted = reply->quote_text[0] && !m->media_kind;
        const int quote_height = quoted ? 35 : 0;
        const int media_side = sticker ? 54 : 68;
        const int max_lines = voice_message ? 0 : has_media ? 3 :
            (show_sender ? 8 : 9) - (quoted ? 2 : 0);
        if (anchor && text_page == UINT32_MAX) {
            unsigned total = 0;
            for (const char *rest = start; *rest; ++total)
                rest = wrap_line(lines[0], rest);
            text_page = total ? (total - 1) / max_lines : 0;
        }
        if (anchor) {
            for (unsigned line = 0; *start && line < text_page * max_lines; ++line)
                start = wrap_line(lines[0], start);
        }
        while (*start && count < max_lines) {
            start = wrap_line(lines[count++], start);
        }
        if (anchor) text_more = *start != 0;
        int widest = 0;
        for (int j = 0; j < count; ++j) {
            int w = (int)(width(lines[j]) * 1.1f) + 1;
            if (w > widest)
                widest = w;
        }
        char sender[VIEW_SENDER];
        memcpy(sender, m->sender, sizeof sender);
        if (show_sender) {
            fit_text(sender, 320);
            int sender_width = (int)(width(sender) * .96f) + 1;
            if (sender_width > widest) widest = sender_width;
        }
        char author[VIEW_SENDER], excerpt[VIEW_QUOTE + 4];
        if (quoted) {
            snprintf(author, sizeof author, "%s", reply->quote_self ? tr("You") :
                     reply->quote_author[0] ? reply->quote_author : tr("Unknown sender"));
            fit_text(author, 270);
            memcpy(excerpt, reply->quote_text, VIEW_QUOTE);
            fit_text(excerpt, 270);
            if (strlen(excerpt) < strlen(reply->quote_text)) {
                fit_text(excerpt, 270 - width("..."));
                strcat(excerpt, "...");
            }
            int w = (int)(width(author) * .92f) + 12;
            if (w > widest) widest = w;
            w = (int)(width(excerpt) * .92f) + 12;
            if (w > widest) widest = w;
        }
        int bubble = widest + 22;
        if (bubble < 72)
            bubble = 72;
        int h = count * 17 + 17 + quote_height + (show_sender ? 15 : 0);
        // Leave room for the time and delivery ticks on the final line.
        if (light_theme && count && !has_media && !voice_message) {
            int with_time = (int)(width(lines[count-1]) * 1.1f) + (m->mine ? 73 : 54);
            if (with_time <= 345) {
                if (bubble < with_time) bubble = with_time;
                h -= 9;
            }
        }
        if(voice_message && h<53)h=53;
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
            draw_tick(x + bubble - 20, bottom - 12, tick);
            if (m->receipt >= 1) draw_tick(x + bubble - 15, bottom - 12, tick);
        }
        label(stamp_x, bottom - 14, m->stamp,
              m->mine ? sent_time : muted, .43f);
        if (m->media_kind == 3) visible_media |= 1u << i;
        int text_y=bottom-h+2;
        if (show_sender) {
            label(x + 10, text_y, sender, accent, .48f);
            text_y += 15;
        }
        if (quoted) {
            u32 stripe = quote_color;
            rounded(x + 6, text_y + 1, bubble - 12, 31, 4,
                    m->mine ? quote_fill : background);
            box(x + 6, text_y + 2, 3, 29, stripe);
            label(x + 16, text_y + 1, author, stripe, .46f);
            label(x + 16, text_y + 15, excerpt, muted, .46f);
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
            bounded_label(x+38,text_y+2,bubble-48,m->audio_active && (live.media_flags & AUDIO_LOADING) ? tr("Loading audio...") : body,ink,.50f);
            C2D_DrawLine(x+40,text_y+28,muted,x+bubble-14,text_y+28,muted,2,0);
            if (m->audio_active && live.audio_progress) {
                int end = x + 40 + (bubble - 54) * live.audio_progress / 100;
                C2D_DrawLine(x+40,text_y+28,accent,end,text_y+28,accent,2,0);
            }
        }
        for (int j = 0; j < count; ++j)
            label(x + 10, text_y + 17 * j, lines[j], ink, .55f);
        bottom -= h + 5;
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
    status_bar(live_busy ? "Loading..." : status, live.online ? accent : muted);
}

static void button(int x, int y, int w, const char *s, bool primary) {
    rounded(x + 1, y + 2, w - 2, KEY_H - 4, 5, primary ? accent : surface);
    centered(x, y + 11, w, s, primary ? background : ink, .53f);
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

static void search_screen(void) {
    box(0,0,320,37,header);
    centered(4,8,68,tr("Back"),header_action,.52f);
    if (search_menu) {
        centered(75,5,170,tr("Search"),header_ink,.65f);
        button(12,52,296,tr("Search this chat"),true);
        button(12,104,296,tr("Name or phone number"),false);
        return;
    }
    char text[132];
    snprintf(text,sizeof text,"%s",message_query);
    fit_text(text,155);
    centered(76,8,164,text,header_ink,.50f);
    centered(242,8,74,tr("Search"),header_action,.50f);
    if (!live.count) centered(10,104,300,tr("No matching messages"),muted,.55f);
    for (int i=0;i<live.count && i<VIEW_ROWS;i++) {
        const LinkViewChat *hit=&live.chats[i];
        int y=41+i*51;
        rounded(9,y,302,47,7,surface);
        snprintf(text,sizeof text,"%s%s",hit->name,(hit->group & 4) ? tr("You") : "");
        fit_text(text,228);
        bounded_label(18,y+3,230,text,accent,.47f);
        label(259,y+3,hit->stamp,muted,.46f);
        snprintf(text,sizeof text,"%s",hit->preview);
        fit_text(text,276);
        bounded_label(18,y+23,284,text,ink,.50f);
    }
    if (live.active_group & RESULTS_PREV) button(9,194,145,tr("Previous"),false);
    if (live.active_group & RESULTS_NEXT) button(166,194,145,tr("Next"),false);
}

// The audio shortcut shares the tab strip when a voice message is selected.
static int filter_width(void) {
    return live.media_flags & AUDIO_AVAILABLE ? 80 : 106;
}

static void lower_screen(void) {
    if (!editing && (search_menu || (live.active_group & RESULTS_OPEN))) { search_screen(); return; }
    if(live.attachment){attachment_screen();return;}
    if (live.active_group & 4) {
        if (live.video_state) {
            label(12,8,tr("Video viewer"),ink,.70f);
            if (live.status[0]) bounded_label(12,48,296,tr(live.status),muted,.51f);
            if (live.video_state == VIDEO_LOADING && !strcmp(live.status,"Downloading video...")) {
                char amount[32];
                snprintf(amount,sizeof amount,"%lu KiB",(unsigned long)(link_video_bytes()/1024));
                centered(0,105,320,amount,ink,.65f);
            } else if (live.video_state <= VIDEO_ENDED) {
                const char *action = live.video_state == VIDEO_ENDED ? tr("Replay") :
                    live.video_state == VIDEO_PAUSED ? tr("Play") : tr("Pause");
                button(86,98,148,action,false);
            }
        } else {
            label(12, 8, tr("Photo viewer"), ink, .70f);
            if (viewer_ready && live.status[0]) bounded_label(12, 40, 296, tr(live.status), muted, .47f);
        }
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
        centered(78, 2, 164, tr("Settings"), header_ink, .64f);
        const char *names[] = {tr("Language"), tr("Keyboard"), tr("Theme")};
        const char *values[] = {language_name(), system_keyboard ? tr("3DS system") : "Whats3DS",
                                light_theme ? tr("Light") : tr("Dark")};
        for (int i=0; i<3; i++) {
            int y = 34 + i*35;
            rounded(10, y, 300, 31, 7, surface);
            bounded_label(20, y+6, 83, names[i], ink, .52f);
            label(109, y+6, "<", accent, .52f);
            centered(122, y+6, 160, values[i], ink, .52f);
            label(287, y+6, ">", accent, .52f);
        }
        const char *prompt = confirm_unlink ? tr("Remove this device from WhatsApp?") :
            settings_error ? settings_error : tr("Linked device");
        bounded_label(16, 137, 288, prompt, ink, .49f);
        if (unlinking) {
            bounded_label(16, 163, 288, tr("Unlinking device..."), muted, .50f);
        } else {
            rounded(10, 157, 174, 33, 7, danger);
            centered(10, 163, 174, confirm_unlink ? tr("Confirm unlink") : tr("Unlink device"), ink, .54f);
            if (confirm_unlink) {
                rounded(190, 157, 120, 33, 7, surface);
                centered(190, 163, 120, tr("Cancel"), ink, .54f);
            }
        }
        char version[150];
        snprintf(version, sizeof version, "%s %s", tr("Version"), live.version);
        bounded_label(12, 194, 205, version, ink, .50f);
        bounded_label(12, 215, live.can_update ? 205 : 296, tr(live.update_status), muted, .47f);
        if (live.can_update) {
            rounded(222, 195, 88, 40, 10, tint);
            centered(222, 205, 88, tr("Update"), ink, .55f);
        }
        return;
    }
    int bar = editing ? 0 : BAR_Y;
    rounded(5, bar+4, editing?231:260,40,17,surface);
    if(!editing && live.active_name[0]) {
        float gy=bar+24;
        C2D_DrawCircleSolid(21,gy,0,9,muted);
        C2D_DrawCircleSolid(21,gy,0,7,surface);
        C2D_DrawCircleSolid(18,gy-2,0,1,ink);
        C2D_DrawCircleSolid(24,gy-2,0,1,ink);
        C2D_DrawLine(18,gy+3,ink,24,gy+3,ink,1,0);
        label(205,bar+12,tr("SD"),muted,.50f);
        rounded(237,bar+17,19,14,2,muted);
        box(242,bar+14,8,4,muted);
        C2D_DrawCircleSolid(247,gy,0,4,surface);
    }
    const char *shown = active_chat.draft;
    const char *placeholder = tr("Message");
    if (search_editing) { shown = search_input; placeholder = search_hint(); }
    // Keep the insertion point visible as the line fills.
    while (width(shown) > (editing ? 222 : 157)) {
        size_t length;
        emoji_token(shown, &length);
        shown += length;
    }
    bounded_label(editing?12:39, bar + 13, editing?222:157, *shown ? shown : placeholder,
                  *shown ? ink : muted, .5f);
    if (!editing) {
        box(0, 0, 320, light_theme ? ROW_Y : 31, header);
        if (light_theme) box(0, ROW_Y, 320, BAR_Y-ROW_Y, surface);
        label(10, 1, "Whats3DS", header_action, .8f);
        if (live.messages) {
            if (!light_theme) rounded(122, 3, 58, 25, 11, tint);
            C2D_DrawLine(130, 15, header_ink, 141, 15, header_ink, 1.5f, 0);
            C2D_DrawLine(130, 15, header_ink, 135, 10, header_ink, 1.5f, 0);
            C2D_DrawLine(130, 15, header_ink, 135, 20, header_ink, 1.5f, 0);
            centered(143, light_theme ? 8 : 5, 37, tr("Star"), header_ink, .46f);
        }
        if (!light_theme) rounded(190, 3, 89, 25, 11, background);
        centered(190, light_theme ? 7 : 5, 89, tr("Search"), header_ink, .50f);
        for (int i = 0; i < 3; ++i)
            C2D_DrawCircleSolid(300, 8+7*i, 0, 1.6f, header_ink);
        if (search_query[0]) {
            char query[121];
            snprintf(query, sizeof query, "%s", search_query);
            fit_text(query, 216);
            rounded(7, 36, 306, 23, 10, tint);
            label(15, 37, query, ink, .50f);
            centered(246, 37, 67, tr("Clear"), ink, .47f);
        } else {
            const char *tabs[] = {tr("All"), tr("Unread"), tr("Groups")};
            for (int i = 0; i < 3; ++i) {
                if (light_theme) {
                    int w = filter_width();
                    bool active = i == live.filter;
                    centered(i*w, 38, w, tabs[i], active ? header_ink : tab_inactive, .51f);
                    if (active) box(i*w, ROW_Y-3, w, 3, header_ink);
                } else {
                    int x = 7 + 76 * i;
                    rounded(x, 36, 69, 23, 11, i == live.filter ? tint : surface);
                    centered(x, 39, 69, tabs[i], ink, .5f);
                }
            }
            if (live.media_flags & AUDIO_AVAILABLE) {
                const char *action = (live.media_flags & AUDIO_LOADING) ? tr("Loading") :
                    (live.media_flags & AUDIO_PLAYING) ? tr("Pause") : tr("Play");
                rounded(239,36,73,23,11,tint);
                centered(239,39,73,action,ink,.46f);
            }
        }
        C2D_DrawCircleSolid(292,bar+24,0,18,action_fill);
        if(active_chat.draft[strspn(active_chat.draft," ")]) {
            C2D_DrawTriangle(284,bar+16,header_ink,302,bar+24,header_ink,284,bar+32,header_ink,0);
            C2D_DrawTriangle(283,bar+22,action_fill,293,bar+24,action_fill,283,bar+26,action_fill,0);
        } else {
            rounded(288,bar+13,8,14,3,header_ink);
            C2D_DrawLine(285,bar+22,header_ink,285,bar+28,header_ink,1.6f,0);
            C2D_DrawLine(299,bar+22,header_ink,299,bar+28,header_ink,1.6f,0);
            C2D_DrawLine(285,bar+28,header_ink,299,bar+28,header_ink,1.6f,0);
            C2D_DrawLine(292,bar+28,header_ink,292,bar+34,header_ink,1.6f,0);
        }
        if (!live.count) {
            const char *empty = search_query[0] ? tr("No matching contacts") :
                live.filter == 1 ? tr("No unread chats") :
                live.filter == 2 ? tr("No group chats") : tr("No conversations");
            label(12, ROW_Y + 10, empty, muted, .55f);
        }
        for (int id = 0; id < live.count; ++id) {
            const LinkViewChat *c = &live.chats[id];
            int y = ROW_Y + id * ROW_H;
            if (id == live.selected) {
                box(0, y, 320, ROW_H, selected_row);
                box(0, y, 3, ROW_H, accent);
            }
            avatar(id, 23, y + 21);
            char name[121]; snprintf(name,sizeof name,"%s",c->name);
            fit_text(name,220/1.22f);
            label(48, y + 1, name, ink, .61f);
            if (c->group & 2) {
                box(271, y + 22, 9, 2, muted);
                box(273, y + 24, 5, 4, muted);
                box(271, y + 28, 9, 2, muted);
                box(275, y + 30, 1, 4, muted);
            }
            label(304 - (int)(width(c->stamp) * .88f), y + 3, c->stamp,
                  c->unread ? accent : muted, .44f);
            char preview[2 * LIMIT + 1];
            const char *text = media_text(c->preview, preview, sizeof preview);
            if (text != preview) snprintf(preview, sizeof preview, "%s", text);
            fit_text(preview,217);
            label(48, y + 21, preview, muted, .47f);
            if (c->unread) {
                char badge[4];
                if (c->unread >= 100) {
                    memcpy(badge, "99+", sizeof badge);
                    rounded(282, y + 23, 26, 18, 8, accent);
                } else {
                    C2D_DrawCircleSolid(295, y + 32, 0, 9, accent);
                    snprintf(badge, sizeof badge, "%u", (unsigned)c->unread);
                }
                label(295 - (int)(width(badge) * .45f), y + 24, badge, background, .45f);
            }
            box(48, y + ROW_H - 1, 262, 1, light_theme ? C2D_Color32(228,232,233,255) : surface);
        }
        return;
    }
    rounded(242, 5, 72, 38, 16, accent);
    centered(242, 12, 72,
          search_editing ? tr("Find") :
          tr("Send"), background, .58f);
    for (int r = 0; r < 3; ++r) {
        const char *const *keys = keyboard_row(keyboard_page, shift, r);
        int left = keyboard_left(keys);
        for (int c = 0; c < KEY_COLUMNS && keys[c]; ++c) {
            int x = left + c * 32, y = KEYBOARD_Y + r * KEY_H;
            rounded(x + 1, y + 2, 30, KEY_H - 4, 5, surface);
            // Keep the accent marks distinct on the 320-pixel display.
            centered(x, y + 7, 32, keys[c], ink, .84f);
        }
    }
    int y = KEYBOARD_Y + 3 * KEY_H;
    button(0, y, 46, keyboard_page == SYMBOLS ? "ABC" : "123", false);
    button(46, y, 49, tr("Shift"), shift && keyboard_page != SYMBOLS);
    button(95, y, 45, keyboard_page == ACCENTS ? "ABC" : "Áé", keyboard_page == ACCENTS);
    button(140, y, 71, tr("Space"), false);
    button(211, y, 53, tr("Del"), false);
    button(264, y, 56, tr("Done"), true);
}

static char *input_text(void) {
    if (search_editing) return search_input;
    return active_chat.draft;
}

static void append(const char *key) {
    if (keyboard_append(input_text(), key)) {
        shift = false;
        if (keyboard_page == ACCENTS) keyboard_page = LETTERS;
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
    shift = false;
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
    char result[4 * LIMIT + 1] = {0};
    swkbdInit(&keyboard, SWKBD_TYPE_NORMAL, 2, LIMIT);
    swkbdSetValidation(&keyboard, SWKBD_ANYTHING, SWKBD_FILTER_CALLBACK, 0);
    swkbdSetFilterCallback(&keyboard, check_input_size, NULL);
    swkbdSetInitialText(&keyboard, input_text());
    swkbdSetHintText(&keyboard, search_editing ? search_hint() : tr("Message"));
    swkbdSetButton(&keyboard, SWKBD_BUTTON_LEFT, tr("Cancel"), false);
    swkbdSetButton(&keyboard, SWKBD_BUTTON_RIGHT, search_editing ? tr("Find") : tr("Done"), true);
    SwkbdButton button = swkbdInputText(&keyboard, result, sizeof result);
    live_post = search_submit = false;
    if (button == SWKBD_BUTTON_CONFIRM) {
        if (strlen(result) > LIMIT) return 2048;
        strcpy(input_text(), result);
        search_submit = search_editing;
    } else if (button == SWKBD_BUTTON_NONE && swkbdGetResult(&keyboard) < 0) {
        // Keep the local editor open when the applet couldn't start.
        return 2048;
    }
    return finish_keyboard();
}

static void tap(int x, int y) {
    if (y < 46 && x >= 242) {
        post();
        return;
    }
    if (y < KEYBOARD_Y || y >= KEYBOARD_Y + 4 * KEY_H)
        return;
    int row = (y - KEYBOARD_Y) / KEY_H;
    if (row < 3) {
        const char *const *keys = keyboard_row(keyboard_page, shift, row);
        int left = keyboard_left(keys);
        if (x >= left && x < 320 - left)
            append(keys[(x - left) / 32]);
    } else if (x < 46) {
        keyboard_page = keyboard_page == SYMBOLS ? LETTERS : SYMBOLS;
        shift = false;
    } else if (x < 95) {
        if (keyboard_page == SYMBOLS) keyboard_page = LETTERS;
        shift = !shift;
    } else if (x < 140) {
        keyboard_page = keyboard_page == ACCENTS ? LETTERS : ACCENTS;
    } else if (x < 211)
        append(" ");
    else if (x < 264) {
        emoji_backspace(input_text());
    } else {
        if (search_editing) search_submit=true;
        editing = false;
    }
}

bool link_ui_prepare(void) {
    if (!C3D_Init(C3D_DEFAULT_CMDBUF_SIZE)) {
        link_diagnostic("Graphics: C3D initialization failed; linear free=%zu\n", linearSpaceFree());
        return false;
    }
    if (!C2D_Init(1024)) {
        link_diagnostic("Graphics: C2D initialization failed; linear free=%zu\n", linearSpaceFree());
        C3D_Fini();
        return false;
    }
    C2D_Prepare();
    live_top=C2D_CreateScreenTarget(GFX_TOP,GFX_LEFT);
    live_bottom=C2D_CreateScreenTarget(GFX_BOTTOM,GFX_LEFT);
    textbuf=C2D_TextBufNew(2048);
    measurebuf=C2D_TextBufNew(256);
    if (!live_top || !live_bottom || !textbuf || !measurebuf) {
        link_diagnostic("Graphics: allocation failed: targets=%d/%d, text=%d/%d\n",
                        live_top != NULL, live_bottom != NULL, textbuf != NULL, measurebuf != NULL);
        if (textbuf) C2D_TextBufDelete(textbuf);
        if (measurebuf) C2D_TextBufDelete(measurebuf);
        C2D_Fini(); C3D_Fini(); return false;
    }
    apply_theme(load_light_theme());
    ui_open=true; editing=false; live_post=false;
    text_page=0; text_more=false;
    system_keyboard=keyboard_load_system();
    settings_error=NULL;
    settings_open=confirm_unlink=unlinking=search_editing=search_submit=false;
    search_menu=false; message_query[0]=0;
    search_query[0]=search_input[0]=0; composed[0]=0; live_busy=false; photos_pending=false;
    return true;
}

void link_ui_start(void) {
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
    gfxSetScreenFormat(GFX_TOP, GSP_BGR8_OES);
    gfxSetScreenFormat(GFX_BOTTOM, GSP_BGR8_OES);
    gfxSetDoubleBuffering(GFX_TOP, true);
    gfxSetDoubleBuffering(GFX_BOTTOM, true);
}
void link_ui_close(void) {
    if (!ui_open) return;
    C3D_FrameSync();
    emoji_close();
    if (viewer_ready) { C3D_TexDelete(&viewer_texture); viewer_ready=false; }
    free(viewer_pixels); viewer_pixels=NULL; viewer_update=viewer_failed=false;
    for (int i=0;i<VIEW_ROWS+1;i++) if (avatar_ready[i]) C3D_TexDelete(&avatar_tex[i]);
    for (int i=0;i<VIEW_PREVIEW_SLOTS;i++) if(media_ready[i]) C3D_TexDelete(&media_tex[i]);
    C2D_TextBufDelete(measurebuf); C2D_TextBufDelete(textbuf);
    C2D_Fini(); C3D_Fini(); ui_open=false;
}
bool link_ui_scrollable(int y) { return !search_menu && !(live.active_group & RESULTS_OPEN) && !live.attachment && !(live.active_group & 4) && !settings_open && !editing && y>=ROW_Y && y<BAR_Y; }
bool link_ui_audio_shortcut(void) {
    return !search_menu && !(live.active_group & RESULTS_OPEN) && !live.attachment && !(live.active_group & 6) && !settings_open && !editing &&
           (live.media_flags & AUDIO_AVAILABLE);
}
uint32_t link_ui_input(uint32_t keys,int x,int y) {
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
        if (touch && x>=9 && x<311 && y>=41 && (y-41)%51<47 && (y-41)/51<live.count)
            return SEARCH_HIT+(y-41)/51;
        return 0;
    }
    if (live.attachment) return attachment_input(keys,x,y);
    if (live.active_group & 4) {
        bool close_touch=(keys & KEY_TOUCH) && x>=10 && x<114 && y>=190 && y<230;
        if (live.video_state && live.video_state <= VIDEO_ENDED &&
            ((keys & KEY_A) || ((keys & KEY_TOUCH) && x>=86 && x<234 && y>=98 && y<142)))
            return 0x20000000;
        if ((live.media_flags & CAN_SAVE_PHOTO) && ((!live.video_state && (keys & KEY_A)) ||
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
        if ((keys & KEY_B) || ((keys & KEY_TOUCH) && y<30 && x<90)) {
            if (confirm_unlink) confirm_unlink=false;
            else settings_open=false;
            return 2048;
        }
        bool language_tap = (keys & KEY_TOUCH) && x >= 10 && x < 310 && y >= 34 && y < 65;
        if (!unlinking && !confirm_unlink && (language_tap || (keys & (KEY_LEFT | KEY_RIGHT)))) {
            bool previous = language_tap ? x >= 100 && x < 140 : (keys & KEY_LEFT) != 0;
            settings_error = language_step(previous ? -1 : 1) ? NULL : tr("Could not save language");
            return 2048;
        }
        if (!unlinking && !confirm_unlink && (keys & KEY_TOUCH) &&
            x >= 10 && x < 310 && y >= 69 && y < 100) {
            if (keyboard_save_system(!system_keyboard)) {
                system_keyboard = !system_keyboard;
                settings_error = NULL;
            } else settings_error = tr("Could not save keyboard");
            return 2048;
        }
        if (!unlinking && !confirm_unlink && (keys & KEY_TOUCH) &&
            x >= 10 && x < 310 && y >= 104 && y < 135) {
            if (save_theme(!light_theme)) {
                apply_theme(!light_theme);
                settings_error = NULL;
            } else settings_error = tr("Could not save theme");
            return 2048;
        }
        if (live.can_update && !unlinking && !confirm_unlink && (keys & KEY_TOUCH) &&
            x>=222 && y>=195 && y<235) return 0x200000;
        if (!unlinking && (keys & KEY_TOUCH) && y>=157 && y<190) {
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
        else if (keys & KEY_TOUCH) tap(x,y);
        else if (keys & KEY_A) post();
        if (!editing) return finish_keyboard();
        return keys ? 2048 : 0;
    }
    if ((keys & KEY_TOUCH) && y<32 && x>=282) {
        settings_open=true;
        return 2048;
    }
    if ((keys & KEY_TOUCH) && y<32 && x>=190) {
        if (!live.active_name[0]) return start_search(false);
        message_query[0]=0;
        search_menu=true;
        return 2048;
    }
    if ((keys & KEY_TOUCH) && y < 31 && x >= 122 && x < 180 && live.messages)
        return 0x8000000;
    if ((keys & KEY_TOUCH) && search_query[0] && y>=36 && y<59 && x>=246) {
        search_query[0]=composed[0]=0;
        return 0x4000;
    }
    if (live.active_name[0] && (keys & KEY_TOUCH) && y>=195) {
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
    if (live.active_name[0] && ((keys & KEY_A) || ((keys & KEY_TOUCH) && y>=195))) {
        open_keyboard(); return 512;
    }
    if (keys & KEY_TOUCH) {
        if (y>=65 && y<194) return 0x10000 | ((y-65)/43);
        if (light_theme && !search_query[0] && y>=32 && y<ROW_Y) {
            if (x>=240 && (live.media_flags & AUDIO_AVAILABLE)) return 0x2000000;
            int index = x / filter_width();
            return 0x20000 | (index < 3 ? index : 2);
        }
        if (!search_query[0] && y>=36 && y<59) {
            if (x>=239 && (live.media_flags & AUDIO_AVAILABLE)) return 0x2000000;
            if (x>=7 && x<235) return 0x20000 | ((x-7)/76);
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
size_t link_ui_draft(char *out,size_t size) {
    size_t n=strlen(composed);
    if (n>=size) n=size-1;
    memcpy(out,composed,n); out[n]=0; return n;
}
void link_ui_draw(const LinkView *view,const uint8_t *photo) {
    char local_draft[LIMIT+1];
    if (editing) memcpy(local_draft,active_chat.draft,sizeof local_draft);
    if (memcmp(live.text_cursor, view->text_cursor, sizeof live.text_cursor)) {
        text_page = (view->text_flags & TEXT_FROM_END) ? UINT32_MAX : 0;
        text_more = false;
    }
    memcpy(&live,view,sizeof live);
    if (live.count>VIEW_ROWS || live.messages>VIEW_MESSAGES || live.filter>2 ||
        (live.selected!=255 && live.selected>=live.count)) return;
    // Never let malformed guest strings escape their fixed field.
    live.version[sizeof live.version-1]=live.update_status[sizeof live.update_status-1]=0;
    live.status[120]=live.draft[120]=0;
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
    if (photo) memcpy(pending_photos,photo,sizeof pending_photos);
    else memset(pending_photos,0,sizeof pending_photos);
    photos_pending=true;
}
void link_ui_busy(bool busy) { live_busy=busy; }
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
    emoji_begin_frame();
    link_ui_upload();
    upload_viewer();
    C2D_TextBufClear(textbuf);
    C2D_TargetClear(live_top,background); C2D_SceneBegin(live_top); top_screen();
    C2D_TargetClear(live_bottom,background); C2D_SceneBegin(live_bottom); lower_screen();
    emoji_end_frame();
    C3D_FrameEnd(0);
    return true;
}

int main(int argc, char **argv) {
    return link_mode(argc > 0 ? argv[0] : NULL);
}
