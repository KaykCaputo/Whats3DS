#include <3ds.h>
#include <citro2d.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "link/view.h"
#include "link/texture.h"
#include "link/emoji.h"

enum {
    LIMIT = 120,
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
static C3D_Tex media_tex[VIEW_MEDIA_SLOTS];
static bool media_ready[VIEW_MEDIA_SLOTS];
static uint8_t live_media[VIEW_MEDIA_SLOTS*VIEW_MEDIA_STRIDE];
static const Tex3DS_SubTexture avatar_sub={.width=40,.height=40,.left=0,.top=1,.right=40.0f/64,.bottom=1-40.0f/64};
static const Tex3DS_SubTexture media_sub={
    .width=VIEW_MEDIA_SIDE, .height=VIEW_MEDIA_SIDE, .left=0, .top=1,
    .right=VIEW_MEDIA_SIDE/64.0f, .bottom=1-VIEW_MEDIA_SIDE/64.0f
};
static bool live_post, search_editing, search_submit;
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
static bool editing, shift, symbols;
static unsigned text_page;
static bool text_more;
static C2D_TextBuf textbuf, measurebuf;
static u32 background, surface, ink, muted, accent, tint, white;
static const char *letters[] = {"qwertyuiop", "asdfghjkl", "zxcvbnm"};
static const char *upper[] = {"QWERTYUIOP", "ASDFGHJKL", "ZXCVBNM"};
static const char *punct[] = {"1234567890", "@#$%&*-+=", "!?.,:/;"};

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
            int id=scalar>=0x2600?emoji_index(scalar):-1;
            if(id>=0) {
                if(used){run[used]=0;x+=text_run(run,buf,x,y,size,color,draw);used=0;}
                if(draw)emoji_draw(id,x,y+1,size*1.75f);
                x+=28*size;
                s+=n;
                while(*s){size_t next;unsigned c=utf8_scalar(s,&next);if(c==0xfe0f || (c>=0x1f3fb&&c<=0x1f3ff))s+=next;else break;}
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
    s[lo]=0;
}

static const char *wrap_line(char *line, const char *s) {
    size_t available = strcspn(s, "\n");
    memcpy(line, s, available);
    line[available] = 0;
    fit_text(line, 270 / 1.1f);
    size_t n = strlen(line);
    if (!n && available) {
        n = 1;
        while (((unsigned char)s[n] & 0xc0) == 0x80) ++n;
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
        label(x-5,y-10,initial,white,.58f);
    }
}

static void status_bar(const char *status, u32 indicator) {
    const char *credit = "Made By Kayk Caputo";
    const int right = 390 - (int)(width(credit) * .92f);
    char text[121];
    snprintf(text, sizeof text, "%s", status);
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
    if (live.active_group & 4) {
        if (viewer_ready) {
            C2D_Image image={&viewer_texture,&viewer_sub};
            float sx=400.0f/viewer_sub.width, sy=240.0f/viewer_sub.height;
            float scale=sx<sy?sx:sy;
            C2D_DrawImageAt(image,(400-viewer_sub.width*scale)/2,
                           (240-viewer_sub.height*scale)/2,0,NULL,scale,scale);
        } else {
            label(18,104,viewer_failed ? "Display memory unavailable" : live.status,ink,.65f);
        }
        return;
    }
    if ((live.active_group & 2) && media_ready[0] && live_media[0]) {
        box(0, 0, 400, 34, surface);
        label(12, 4, "View-once photo", ink, .65f);
        C2D_Image image = {&media_tex[0], &media_sub};
        C2D_DrawImageAt(image, 116, 43, 0, NULL, 3.5f, 3.5f);
        status_bar("B or Y to close", accent);
        return;
    }
    if (!live.active_name[0]) {
        box(0,0,400,34,surface);
        label(12,4,"Whats3DS",accent,.8f);
        char state[121];
        snprintf(state, sizeof state, "%s", live_busy ? "Loading chats..." : live.status);
        fit_text(state, 376 / 1.16f);
        label(12,100,state,muted,.58f);
        status_bar("", muted);
        return;
    }
    const Chat *chat = &active_chat;
    box(0, 0, 400, 34, surface);
    avatar(ACTIVE_CHAT, 19, 17);
    char title[121]; snprintf(title,sizeof title,"%s",live.active_name);
    fit_text(title,345/1.3f);
    label(41, 4, title, white, .65f);
    text_more = false;
    int bottom = 217;
    for (int i = chat->count - 1; i >= 0; --i) {
        const Message *m = &chat->history[i];
        const bool anchor = i == chat->count - 1;
        char lines[10][VIEW_BODY_BYTES];
        int count = 0;
        const char *start = m->text;
        bool has_media = m->media_kind != 0;
        bool sticker = m->media_kind == 2;
        int slot = (int)m->preview_slot - 1;
        bool has_preview = slot >= 0 && slot < VIEW_MEDIA_SLOTS && media_ready[slot] &&
                           live_media[slot*VIEW_MEDIA_STRIDE];
        if (has_media && !sticker && !strncmp(start, "[Image]", 7)) {
            start += 7;
            while (*start == ' ') ++start;
        } else if (has_media && sticker) {
            start = "";
        }
        const bool show_sender = (live.active_group & 1) && !m->mine && m->sender[0];
        const int media_side = sticker ? 54 : 68;
        const int max_lines = has_media ? 3 : (show_sender ? 8 : 9);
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
        int bubble = widest + 22;
        if (bubble < 72)
            bubble = 72;
        int h = count * 17 + 17 + (show_sender ? 15 : 0);
        if (has_media) {
            if (bubble < media_side + 16) bubble = media_side + 16;
            h += media_side + 6;
        }
        if (bottom - h < 38)
            break;
        int x = m->mine ? 390 - bubble : 10;
        u32 fill = m->mine ? tint : surface;
        rounded(x, bottom - h, bubble, h, 8, fill);
        int stamp_x = x + bubble - 37;
        if (m->mine) {
            stamp_x -= 19;
            u32 tick = m->receipt >= 2 ? C2D_Color32(104,209,250,255) : muted;
            draw_tick(x + bubble - 20, bottom - 12, tick);
            if (m->receipt >= 1) draw_tick(x + bubble - 15, bottom - 12, tick);
        }
        label(stamp_x, bottom - 14, m->stamp,
              m->mine ? C2D_Color32(195,212,209,255) : muted, .43f);
        int text_y=bottom-h+2;
        if (show_sender) {
            label(x + 10, text_y, sender, accent, .48f);
            text_y += 15;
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
                label(left+7, text_y+media_side/2-8, sticker ? "Sticker" : "Image", muted, .43f);
            }
            text_y += media_side + 6;
        }
        for (int j = 0; j < count; ++j)
            label(x + 10, text_y + 17 * j, lines[j], ink, .55f);
        bottom -= h + 5;
    }
    const char *status = live.status;
    if (chat->count && (text_page || text_more || (live.text_flags & (TEXT_EARLIER | TEXT_LATER))) &&
        !strcmp(status, "Connected"))
        status = "Up / Down: Scroll message";
    status_bar(live_busy ? "Loading..." : status, live.online ? accent : muted);
}

static const char *row_keys(int row) {
    return symbols ? punct[row] : shift ? upper[row] : letters[row];
}

static void button(int x, int y, int w, const char *s, bool primary) {
    rounded(x + 1, y + 2, w - 2, KEY_H - 4, 5, primary ? accent : surface);
    label(x + (w - (int)(width(s) * 1.06f)) / 2, y + 11, s,
          primary ? background : ink, .53f);
}

static void lower_screen(void) {
    if (live.active_group & 4) {
        label(12, 8, "Photo viewer", ink, .70f);
        if (viewer_ready && live.status[0]) label(12, 40, live.status, muted, .47f);
        rounded(10, 190, 104, 40, 10, tint);
        label(33, 200, "Close", ink, .56f);
        label(126, 201, "B or Y", muted, .52f);
        return;
    }
    if (settings_open) {
        box(0, 0, 320, 36, surface);
        label(12, 6, "Back", muted, .53f);
        label(114, 4, "Settings", ink, .68f);
        rounded(10, 42, 300, 135, 12, surface);
        label(23, 65, "Linked device", ink, .65f);
        if (confirm_unlink && !unlinking)
            label(23, 93, "Remove this device from WhatsApp?", muted, .51f);
        if (unlinking) {
            label(23, 130, "Unlinking device...", muted, .50f);
        } else {
            rounded(22, 128, 154, 44, 10, C2D_Color32(115,49,56,255));
            label(35, 138, confirm_unlink ? "Confirm unlink" : "Unlink device", ink, .56f);
            if (confirm_unlink) {
                rounded(182, 128, 105, 44, 10, background);
                label(206, 138, "Cancel", ink, .56f);
            }
        }
        char version[32];
        snprintf(version, sizeof version, "Version %s", live.version);
        label(12, 183, version, ink, .50f);
        label(12, 207, live.update_status, muted, .47f);
        if (live.can_update) {
            rounded(222, 187, 88, 40, 10, tint);
            label(237, 198, "Update", ink, .55f);
        }
        return;
    }
    int bar = editing ? 0 : BAR_Y;
    rounded(5, bar + 4, editing ? 231 : 263, 40, 17, surface);
    const char *shown = active_chat.draft;
    const char *placeholder = "Message";
    if (search_editing) { shown = search_input; placeholder = "Name or phone number"; }
    // Keep the insertion point visible as the line fills.
    while (width(shown) > (editing ? 222 : 246)) {
        size_t length;
        utf8_scalar(shown, &length);
        shown += length;
    }
    label(12, bar + 13, *shown ? shown : placeholder,
          *shown ? ink : muted, .5f);
    if (!editing) {
        box(0, 0, 320, 31, surface);
        label(10, 1, "Whats3DS", accent, .8f);
        rounded(190, 3, 89, 25, 11, background);
        label(205, 5, "Search", ink, .50f);
        for (int i = 0; i < 3; ++i)
            C2D_DrawCircleSolid(300, 8+7*i, 0, 1.6f, ink);
        if (search_query[0]) {
            char query[121];
            snprintf(query, sizeof query, "%s", search_query);
            fit_text(query, 216);
            rounded(7, 36, 306, 23, 10, tint);
            label(15, 37, query, ink, .50f);
            label(265, 37, "Clear", ink, .47f);
        } else {
            static const char *tabs[] = {"All", "Unread", "Groups"};
            for (int i = 0; i < 3; ++i) {
                int x = 7 + 76 * i;
                rounded(x, 36, 69, 23, 11, i == live.filter ? tint : surface);
                label(x + (69 - (int)width(tabs[i])) / 2, 39, tabs[i], ink, .5f);
            }
        }
        C2D_DrawCircleSolid(292, bar + 24, 0, 18, tint);
        C2D_DrawTriangle(284, bar + 16, white, 302, bar + 24, white, 284,
                         bar + 32, white, 0);
        C2D_DrawTriangle(283, bar + 22, tint, 293, bar + 24, tint, 283,
                         bar + 26, tint, 0);
        if (!live.count) {
            const char *empty = search_query[0] ? "No matching contacts" :
                live.filter == 1 ? "No unread chats" :
                live.filter == 2 ? "No group chats" : "No conversations";
            label(12, ROW_Y + 10, empty, muted, .55f);
        }
        for (int id = 0; id < live.count; ++id) {
            const LinkViewChat *c = &live.chats[id];
            int y = ROW_Y + id * ROW_H;
            if (id == live.selected) {
                box(0, y, 320, ROW_H, C2D_Color32(46, 62, 69, 255));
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
            char preview[LIMIT + 1];
            memcpy(preview, c->preview, sizeof preview);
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
            box(48, y + ROW_H - 1, 262, 1, surface);
        }
        return;
    }
    rounded(242, 5, 72, 38, 16, accent);
    label(254, 12,
          search_editing ? "Find" :
          "Send", background, .58f);
    for (int r = 0; r < 3; ++r) {
        const char *keys = row_keys(r);
        int len = (int)strlen(keys), left = (320 - 32 * len) / 2;
        for (int c = 0; c < len; ++c) {
            char key[] = {keys[c], 0};
            button(left + c * 32, KEYBOARD_Y + r * KEY_H, 32, key, false);
        }
    }
    int y = KEYBOARD_Y + 3 * KEY_H;
    button(0, y, 52, symbols ? "ABC" : "123", false);
    button(52, y, 54, "Shift", shift && !symbols);
    button(106, y, 105, "Space", false);
    button(211, y, 53, "Del", false);
    button(264, y, 56, "Done", true);
}

static char *input_text(void) {
    if (search_editing) return search_input;
    return active_chat.draft;
}

static void append(char key) {
    char *draft = input_text();
    size_t len = strlen(draft);
    if (len < LIMIT) {
        draft[len] = key;
        draft[len + 1] = 0;
        shift = false;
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
    shift = symbols = false;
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
        const char *keys = row_keys(row);
        int len = (int)strlen(keys), left = (320 - 32 * len) / 2;
        if (x >= left && x < left + 32 * len)
            append(keys[(x - left) / 32]);
    } else if (x < 52)
        symbols = !symbols;
    else if (x < 106) {
        symbols = false;
        shift = !shift;
    } else if (x < 211)
        append(' ');
    else if (x < 264) {
        char *draft = input_text();
        if (*draft)
            draft[strlen(draft) - 1] = 0;
    } else {
        if (search_editing) search_submit=true;
        editing = false;
    }
}

bool link_ui_open(void) {
    gfxSetScreenFormat(GFX_TOP, GSP_BGR8_OES);
    gfxSetScreenFormat(GFX_BOTTOM, GSP_BGR8_OES);
    gfxSetDoubleBuffering(GFX_TOP,true);
    gfxSetDoubleBuffering(GFX_BOTTOM,true);
    if (!C3D_Init(C3D_DEFAULT_CMDBUF_SIZE)) return false;
    if (!C2D_Init(1024)) { C3D_Fini(); return false; }
    C2D_Prepare();
    live_top=C2D_CreateScreenTarget(GFX_TOP,GFX_LEFT);
    live_bottom=C2D_CreateScreenTarget(GFX_BOTTOM,GFX_LEFT);
    textbuf=C2D_TextBufNew(2048);
    measurebuf=C2D_TextBufNew(256);
    if (!live_top || !live_bottom || !textbuf || !measurebuf) {
        if (textbuf) C2D_TextBufDelete(textbuf);
        if (measurebuf) C2D_TextBufDelete(measurebuf);
        C2D_Fini(); C3D_Fini(); return false;
    }
    background=C2D_Color32(16,26,34,255); surface=C2D_Color32(29,45,55,255);
    white=ink=C2D_Color32(237,245,244,255); muted=C2D_Color32(176,196,195,255);
    accent=C2D_Color32(111,222,173,255); tint=C2D_Color32(32,91,77,255);
    ui_open=true; editing=false; live_post=false;
    text_page=0; text_more=false;
    settings_open=confirm_unlink=unlinking=search_editing=search_submit=false;
    search_query[0]=search_input[0]=0; composed[0]=0; live_busy=false; photos_pending=false;
    memset(live_avatars,0,sizeof live_avatars);
    for (int i=0;i<VIEW_ROWS+1;i++) {
        avatar_ready[i]=C3D_TexInit(&avatar_tex[i],64,64,GPU_RGBA8);
        if (avatar_ready[i]) C3D_TexSetFilter(&avatar_tex[i],GPU_LINEAR,GPU_LINEAR);
    }
    emoji_open();
    memset(live_media,0,sizeof live_media);
    for (int i=0;i<VIEW_MEDIA_SLOTS;i++) {
        media_ready[i]=C3D_TexInit(&media_tex[i],64,64,GPU_RGBA8);
        if(media_ready[i]) C3D_TexSetFilter(&media_tex[i],GPU_LINEAR,GPU_LINEAR);
    }
    return true;
}
void link_ui_close(void) {
    if (!ui_open) return;
    C3D_FrameSync();
    emoji_close();
    if (viewer_ready) { C3D_TexDelete(&viewer_texture); viewer_ready=false; }
    free(viewer_pixels); viewer_pixels=NULL; viewer_update=viewer_failed=false;
    for (int i=0;i<VIEW_ROWS+1;i++) if (avatar_ready[i]) C3D_TexDelete(&avatar_tex[i]);
    for (int i=0;i<VIEW_MEDIA_SLOTS;i++) if(media_ready[i]) C3D_TexDelete(&media_tex[i]);
    C2D_TextBufDelete(measurebuf); C2D_TextBufDelete(textbuf);
    C2D_Fini(); C3D_Fini(); ui_open=false;
}
bool link_ui_scrollable(int y) { return !(live.active_group & 4) && !settings_open && !editing && y>=ROW_Y && y<BAR_Y; }
uint32_t link_ui_input(uint32_t keys,int x,int y) {
    if (keys & KEY_START) return 32;
    if (live.active_group & 4) {
        bool close_touch=(keys & KEY_TOUCH) && x>=10 && x<114 && y>=190 && y<230;
        return close_touch || (keys & (KEY_Y | KEY_B)) ? 0x80000 : 0;
    }
    if (live.active_group & 2) return (keys & (KEY_Y | KEY_B)) ? 0x80000 : 0;
    if (!editing && !settings_open && (keys & KEY_Y)) return 0x80000;
    if (!editing && !settings_open && (keys & KEY_SELECT)) return 0x100000;
    if (settings_open) {
        if ((keys & KEY_B) || ((keys & KEY_TOUCH) && y<36 && x<90)) {
            if (confirm_unlink) confirm_unlink=false;
            else settings_open=false;
            return 2048;
        }
        if (live.can_update && !unlinking && !confirm_unlink && (keys & KEY_TOUCH) &&
            x>=222 && y>=187 && y<227) return 0x200000;
        if (!unlinking && (keys & KEY_TOUCH) && y>=128 && y<172) {
            if (x>=22 && x<176) {
                if (confirm_unlink) {
                    confirm_unlink=false;
                    unlinking=true;
                    return 0x40000;
                }
                confirm_unlink=true;
                return 2048;
            }
            if (confirm_unlink && x>=182 && x<287) {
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
        if (!editing) {
            if (search_editing) {
                search_editing=false;
                if (!search_submit) return 0x8000;
                memcpy(search_query, search_input, sizeof search_query);
                memcpy(composed, search_query, sizeof composed);
                return 0x4000;
            }
            memcpy(composed,active_chat.draft,sizeof composed);
            return live_post ? 16 : 1024;
        }
        return keys ? 2048 : 0;
    }
    if ((keys & KEY_TOUCH) && y<32 && x>=282) {
        settings_open=true;
        return 2048;
    }
    if ((keys & KEY_TOUCH) && y<32 && x>=190) {
        memcpy(search_input, search_query, sizeof search_input);
        search_editing=true;
        open_keyboard();
        return 512;
    }
    if ((keys & KEY_TOUCH) && search_query[0] && y>=36 && y<59 && x>=246) {
        search_query[0]=composed[0]=0;
        return 0x4000;
    }
    if (live.active_name[0] && ((keys & KEY_A) || ((keys & KEY_TOUCH) && y>=195))) {
        if ((keys & KEY_TOUCH) && x>=273 && active_chat.draft[strspn(active_chat.draft," ")]) {
            memcpy(composed,active_chat.draft,sizeof composed); return 16;
        }
        open_keyboard(); return 512;
    }
    if (keys & KEY_TOUCH) {
        if (y>=65 && y<194) return 0x10000 | ((y-65)/43);
        if (!search_query[0] && y>=36 && y<59 && x>=7 && x<235) return 0x20000 | ((x-7)/76);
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
           ((keys&KEY_RIGHT)?8:0)|((keys&KEY_L)?64:0)|((keys&KEY_R)?128:0)|((keys&KEY_X)?256:0);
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
            memcpy(chat->history[i].text,live.history[i].body,sizeof chat->history[i].text);
            memcpy(chat->history[i].sender,live.history[i].sender,sizeof chat->history[i].sender);
            memcpy(chat->history[i].stamp,live.history[i].stamp,sizeof chat->history[i].stamp);
            chat->history[i].mine=(live.history[i].mine & 1) != 0;
            chat->history[i].receipt=(live.history[i].mine >> 1) & 3;
            chat->history[i].media_kind=(live.history[i].mine >> 3) & 3;
            chat->history[i].preview_slot=(live.history[i].mine >> 5) & 3;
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
    for (int i=0;i<VIEW_MEDIA_SLOTS;i++) {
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

static void upload_viewer(void) {
    if (!viewer_update) return;
    viewer_update=false;
    if (viewer_ready) {
        C3D_TexDelete(&viewer_texture);
        viewer_ready=false;
    }
    viewer_failed=false;
    if (!viewer_pixels) return;
    uint32_t width = viewer_width, height = viewer_height;
    uint32_t tw, th;
    for (;;) {
        tw = texture_side(width);
        th = texture_side(height);
        viewer_ready = C3D_TexInit(&viewer_texture, tw, th, GPU_RGB565);
        if (viewer_ready || (width <= 48 && height <= 48)) break;
        width = width > 1 ? width / 2 : 1;
        height = height > 1 ? height / 2 : 1;
    }
    viewer_failed = !viewer_ready;
    if (viewer_ready) {
        uint16_t *dst = viewer_texture.data;
        memset(dst, 0, (size_t)tw * th * sizeof *dst);
        for (uint32_t y = 0; y < height; ++y) {
            for (uint32_t x = 0; x < width; ++x) {
                uint32_t sy = y * viewer_height / height;
                uint32_t sx = x * viewer_width / width;
                dst[tiled_offset(x, y, tw) / 4] = viewer_pixels[sy * viewer_width + sx];
            }
        }
        viewer_sub = (Tex3DS_SubTexture){
            .width = width, .height = height, .left = 0, .top = 1,
            .right = (float)width / tw, .bottom = 1 - (float)height / th
        };
        C3D_TexSetFilter(&viewer_texture,GPU_LINEAR,GPU_LINEAR);
        C3D_TexFlush(&viewer_texture);
    }
    free(viewer_pixels);
    viewer_pixels=NULL;
}
uint32_t link_ui_visible_media(void) { return visible_media; }
bool link_ui_redraw(void) {
    if (!C3D_FrameBegin(C3D_FRAME_NONBLOCK)) return false;
    link_ui_upload();
    upload_viewer();
    C2D_TextBufClear(textbuf);
    C2D_TargetClear(live_top,background); C2D_SceneBegin(live_top); top_screen();
    C2D_TargetClear(live_bottom,background); C2D_SceneBegin(live_bottom); lower_screen();
    C3D_FrameEnd(0);
    return true;
}

int main(int argc, char **argv) {
    return link_mode(argc > 0 ? argv[0] : NULL);
}
