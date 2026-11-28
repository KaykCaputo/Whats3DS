#include <3ds.h>
#include <citro2d.h>
#include <stdbool.h>
#include <stdio.h>
#include <string.h>

enum {
    CHAT_COUNT = 3,
    HISTORY = 12,
    LIMIT = 120,
    ROW_Y = 65,
    ROW_H = 43,
    BAR_Y = 195,
    KEYBOARD_Y = 52,
    KEY_H = 44
};

typedef struct {
    char text[LIMIT + 1];
    bool mine;
    char stamp[6];
} Message;

typedef struct {
    const char *name;
    Message history[HISTORY];
    int count;
    char draft[LIMIT + 1];
    int unread;
} Chat;

static Chat chats[CHAT_COUNT+1];
enum Filter { ALL, UNREAD, GROUPS };
static enum Filter filter;
int link_mode(void);
#include "link/view.h"
#include "link/texture.h"
#include "link/emoji.h"
static bool ui_open;
static LinkView live;
static uint8_t live_avatars[(VIEW_ROWS+1)*VIEW_AVATAR_STRIDE];
static C3D_Tex avatar_tex[VIEW_ROWS+1];
static bool avatar_ready[VIEW_ROWS+1];
static C3D_Tex media_tex[VIEW_MESSAGES];
static bool media_ready[VIEW_MESSAGES];
static uint8_t live_media[VIEW_MESSAGES*VIEW_AVATAR_STRIDE];
static const Tex3DS_SubTexture avatar_sub={.width=40,.height=40,.left=0,.top=1,.right=40.0f/64,.bottom=1-40.0f/64};
static bool live_post;
static char composed[LIMIT+1];
static C3D_RenderTarget *live_top, *live_bottom;
static uint8_t pending_photos[VIEW_PHOTO_SIZE];
static bool live_busy;
static bool photos_pending;
static int active;
static bool editing, shift, symbols;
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

static size_t wrap_line(char *line, const char *s) {
    size_t n = strlen(s);
    memcpy(line, s, n + 1);
    if (n > 1 && width(line)*1.1f>270) {
        // Find a fitting UTF-8 boundary with logarithmic text measurements.
        size_t lo=0,hi=n;
        while (lo<hi) {
            size_t mid=(lo+hi+1)/2;
            char saved=line[mid]; line[mid]=0;
            bool fits=width(line)*1.1f<=270;
            line[mid]=saved;
            if (fits) lo=mid; else hi=mid-1;
        }
        n=lo;
        while (n && ((unsigned char)line[n]&0xc0)==0x80) --n;
        if (!n) { n=1; while (((unsigned char)line[n]&0xc0)==0x80) ++n; }
        line[n]=0;
    }
    if (s[n] && s[n] != ' ') {
        char *space = strrchr(line, ' ');
        if (space && space != line) {
            n = (size_t)(space - line);
            line[n] = 0;
        }
    }
    return n;
}

static int chat_at_row(int row) {
    return row >= 0 && row < live.count ? row : -1;
}

static void avatar(int id, int x, int y) {
    C2D_DrawCircleSolid(x,y,0,15,C2D_Color32(77,127,125,255));
    const uint8_t *photo=live_avatars+id*VIEW_AVATAR_STRIDE;
    if (photo[0] && avatar_ready[id]) {
        C2D_Image image={&avatar_tex[id],&avatar_sub};
        C2D_DrawImageAt(image,x-14,y-14,0,NULL,.7f,.7f);
    } else {
        char initial[5]={0};
        const char *name=chats[id].name;
        if (!*name) initial[0]='?';
        else { size_t n=1; while (n<4 && ((unsigned char)name[n]&0xc0)==0x80) n++; memcpy(initial,name,n); }
        label(x-5,y-10,initial,white,.58f);
    }
}

static void top_screen(void) {
    if (!live.active_name[0]) {
        box(0,0,400,34,surface);
        label(12,4,"Whats3DS",accent,.8f);
        label(12,100,"Waiting for conversations...",muted,.6f);
        label(12,223,live.online ? "Connected" : "Reconnecting...",muted,.46f);
        return;
    }
    Chat *chat = &chats[active];
    box(0, 0, 400, 34, surface);
    avatar(active, 19, 17);
    char title[121]; snprintf(title,sizeof title,"%s",chat->name);
    fit_text(title,345/1.3f);
    label(41, 0, title, white, .65f);
    label(41, 17,
          ((live.active_group) ? "Group conversation" : "Private conversation"),
          muted, .44f);
    box(0, 222, 400, 18, surface);
    C2D_DrawCircleSolid(12, 231, 0, 3, muted);
    label(21, 223,
          (live_busy ? "Loading..." : live.status),
          muted, .46f);
    label(339, 223, "Whats3DS", muted, .46f);
    int bottom = 217;
    for (int i = chat->count - 1; i >= 0; --i) {
        Message *m = &chat->history[i];
        char lines[10][LIMIT + 1];
        int count = 0;
        const char *start = m->text;
        while (*start && count < 10) {
            start += wrap_line(lines[count++], start);
            while (*start == ' ')
                ++start;
        }
        int widest = 0;
        for (int j = 0; j < count; ++j) {
            int w = (int)(width(lines[j]) * 1.1f) + 1;
            if (w > widest)
                widest = w;
        }
        int bubble = widest + 22;
        if (bubble < 216)
            bubble = 216;
        int h = count * 17 + 17;
        bool has_media=i<VIEW_MESSAGES && media_ready[i] && live_media[i*VIEW_AVATAR_STRIDE];
        if(has_media) h+=64;
        if (bottom - h < 50)
            break;
        int x = m->mine ? 390 - bubble : 10;
        u32 fill = m->mine ? tint : surface;
        rounded(x, bottom - h, bubble, h, 6, fill);
        label(x + bubble - 37, bottom - 13, m->stamp, muted, .39f);
        int text_y=bottom-h+2;
        if(has_media){
            C2D_Image image={&media_tex[i],&avatar_sub};
            C2D_DrawImageAt(image,x+10,text_y,0,NULL,1.5f,1.5f);text_y+=64;
        }
        for (int j = 0; j < count; ++j)
            label(x + 10, text_y + 17 * j, lines[j], ink, .55f);
        bottom -= h + 5;
    }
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
    Chat *chat = &chats[active];
    int bar = editing ? 0 : BAR_Y;
    rounded(5, bar + 4, editing ? 231 : 263, 40, 17, surface);
    const char *shown = chat->draft;
    // Keep the insertion point visible as the line fills.
    while (width(shown) > (editing ? 222 : 246))
        ++shown;
    label(12, bar + 13, *shown ? shown : "Write a message...",
          *shown ? ink : muted, .5f);
    if (!editing) {
        box(0, 0, 320, 31, surface);
        label(10, 1, "Whats3DS", accent, .8f);
        label(229,5,live.online ? "Connected" : "Offline",accent,.53f);
        static const char *tabs[] = {"All", "Unread", "Groups"};
        for (int i = 0; i < 3; ++i) {
            int x = 7 + 76 * i;
            rounded(x, 36, 69, 23, 11, i == (int)filter ? tint : surface);
            label(x + (69 - (int)width(tabs[i])) / 2, 39, tabs[i], ink, .5f);
        }
        label(238,39,"Swipe",muted,.43f);
        C2D_DrawCircleSolid(292, bar + 24, 0, 18, tint);
        C2D_DrawTriangle(284, bar + 16, white, 302, bar + 24, white, 284,
                         bar + 32, white, 0);
        C2D_DrawTriangle(283, bar + 22, tint, 293, bar + 24, tint, 283,
                         bar + 26, tint, 0);
        for (int r = 0; r < CHAT_COUNT; ++r) {
            int id = chat_at_row(r);
            if (id < 0) {
                if (!r)
                    label(12, ROW_Y + 10,
                          "No conversations", muted, .55f);
                break;
            }
            Chat *c = &chats[id];
            int y = ROW_Y + r * ROW_H;
            if (
                id == live.selected) {
                box(0, y, 320, ROW_H, C2D_Color32(46, 62, 69, 255));
                box(0, y, 3, ROW_H, accent);
            }
            avatar(id, 23, y + 21);
            char name[121]; snprintf(name,sizeof name,"%s",c->name);
            fit_text(name,220/1.22f);
            label(48, y + 1, name, ink, .61f);
            if ((live.chats[id].group & 2)) {
                box(270,y+24,9,5,muted); box(273,y+20,3,13,muted);
            }
            label(276, y + 3,
                  live.chats[id].stamp,
                  c->unread ? accent : muted, .44f);
            char preview[LIMIT + 9];
            snprintf(preview, sizeof preview, "%s%s",
                     c->draft[0] ? "Draft: " : "",
                     c->draft[0] ? c->draft :
                     live.chats[id].preview);
            fit_text(preview,217);
            label(48, y + 21, preview, c->draft[0] ? accent : muted, .47f);
            if (c->unread) {
                C2D_DrawCircleSolid(295, y + 32, 0, 9, accent);
                char badge[4];
                snprintf(badge, sizeof badge, "%u", (unsigned)c->unread % 100);
                label(292, y + 24, badge, background, .45f);
            }
            box(48, y + ROW_H - 1, 262, 1, surface);
        }
        return;
    }
    rounded(242, 5, 72, 38, 16, accent);
    label(255, 12, "Send", background, .58f);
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

static void append(char key) {
    char *draft = chats[active].draft;
    size_t len = strlen(draft);
    if (len < LIMIT) {
        draft[len] = key;
        draft[len + 1] = 0;
        shift = false;
    }
}

static void post(void) {
    Chat *chat = &chats[active];
    if (!chat->draft[strspn(chat->draft, " ")])
        return;
    live_post = true;
    editing = false;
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
        char *draft = chats[active].draft;
        if (*draft) {
            draft[strlen(draft) - 1] = 0;
        }
    } else
        editing = false;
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
    background=C2D_Color32(15,31,43,255); surface=C2D_Color32(34,52,64,255);
    white=ink=C2D_Color32(237,245,244,255); muted=C2D_Color32(176,196,195,255);
    accent=C2D_Color32(114,215,120,255); tint=C2D_Color32(53,99,86,255);
    ui_open=true; editing=false; live_post=false; composed[0]=0; live_busy=false; photos_pending=false;
    memset(live_avatars,0,sizeof live_avatars);
    for (int i=0;i<VIEW_ROWS+1;i++) {
        avatar_ready[i]=C3D_TexInit(&avatar_tex[i],64,64,GPU_RGBA8);
        if (avatar_ready[i]) C3D_TexSetFilter(&avatar_tex[i],GPU_LINEAR,GPU_LINEAR);
    }
    emoji_open();
    memset(live_media,0,sizeof live_media);
    for (int i=0;i<VIEW_MESSAGES;i++) {
        media_ready[i]=C3D_TexInit(&media_tex[i],64,64,GPU_RGBA8);
        if(media_ready[i]) C3D_TexSetFilter(&media_tex[i],GPU_LINEAR,GPU_LINEAR);
    }
    return true;
}
void link_ui_close(void) {
    if (!ui_open) return;
    C3D_FrameSync();
    emoji_close();
    for (int i=0;i<VIEW_ROWS+1;i++) if (avatar_ready[i]) C3D_TexDelete(&avatar_tex[i]);
    for (int i=0;i<VIEW_MESSAGES;i++) if(media_ready[i]) C3D_TexDelete(&media_tex[i]);
    C2D_TextBufDelete(measurebuf); C2D_TextBufDelete(textbuf);
    C2D_Fini(); C3D_Fini(); ui_open=false;
}
bool link_ui_scrollable(int y) { return !editing && y>=ROW_Y && y<BAR_Y; }
uint32_t link_ui_input(uint32_t keys,int x,int y) {
    if (keys & KEY_START) return 32;
    if (editing) {
        live_post=false;
        if (keys & KEY_B) editing=false;
        else if (keys & KEY_TOUCH) tap(x,y);
        else if (keys & KEY_A) post();
        if (!editing) {
            memcpy(composed,chats[active].draft,sizeof composed);
            return live_post ? 16 : 1024;
        }
        return keys ? 2048 : 0;
    }
    if (live.active_name[0] && ((keys & KEY_A) || ((keys & KEY_TOUCH) && y>=195))) {
        if ((keys & KEY_TOUCH) && x>=273 && chats[active].draft[strspn(chats[active].draft," ")]) {
            memcpy(composed,chats[active].draft,sizeof composed); return 16;
        }
        open_keyboard(); return 512;
    }
    if (keys & KEY_TOUCH) {
        if (y>=65 && y<194) return 0x10000 | ((y-65)/43);
        if (y>=36 && y<59 && x>=7 && x<235) return 0x20000 | ((x-7)/76);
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
    if (editing) memcpy(local_draft,chats[active].draft,sizeof local_draft);
    memcpy(&live,view,sizeof live);
    if (live.count>VIEW_ROWS || live.messages>VIEW_MESSAGES || live.filter>2 ||
        (live.selected!=255 && live.selected>=live.count)) return;
    // Never let malformed guest strings escape their fixed field.
    live.status[120]=live.draft[120]=0;
    fit_text(live.status,310/.92f);
    live.active_name[120]=0;
    active=CHAT_COUNT; filter=(enum Filter)live.filter;
    memset(chats,0,sizeof chats);
    for (int i=0;i<CHAT_COUNT;i++) {
        live.chats[i].name[120]=live.chats[i].preview[120]=live.chats[i].stamp[5]=0;
        chats[i].name=live.chats[i].name; chats[i].unread=live.chats[i].unread;
    }
    chats[active].name=live.active_name;
    if (live.active_name[0]) {
        Chat *chat=&chats[active];
        memcpy(chat->draft,editing ? local_draft : live.draft,sizeof chat->draft);
        chat->count=live.messages;
        for (int i=0;i<live.messages;i++) {
            live.history[i].body[120]=live.history[i].stamp[5]=0;
            memcpy(chat->history[i].text,live.history[i].body,sizeof chat->history[i].text);
            memcpy(chat->history[i].stamp,live.history[i].stamp,sizeof chat->history[i].stamp);
            chat->history[i].mine=live.history[i].mine!=0;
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
        const uint8_t *next=photo+(i==VIEW_ROWS?VIEW_ROWS+VIEW_MESSAGES:i)*VIEW_AVATAR_STRIDE;
        if (!memcmp(old,next,VIEW_AVATAR_STRIDE)) continue;
        if (next[0] && avatar_ready[i]) {
            upload_thumb(&avatar_tex[i],next+1,40,true);
        }
        memcpy(old,next,VIEW_AVATAR_STRIDE);
    }
    for (int i=0;i<VIEW_MESSAGES;i++) {
        uint8_t *old=live_media+i*VIEW_AVATAR_STRIDE;
        const uint8_t *next=photo+(VIEW_ROWS+i)*VIEW_AVATAR_STRIDE;
        if(!memcmp(old,next,VIEW_AVATAR_STRIDE))continue;
        if(next[0]&&media_ready[i]) upload_thumb(&media_tex[i],next+1,40,false);
        memcpy(old,next,VIEW_AVATAR_STRIDE);
    }
    photos_pending=false;
}
bool link_ui_redraw(void) {
    if (!C3D_FrameBegin(C3D_FRAME_NONBLOCK)) return false;
    link_ui_upload();
    C2D_TextBufClear(textbuf);
    C2D_TargetClear(live_top,background); C2D_SceneBegin(live_top); top_screen();
    C2D_TargetClear(live_bottom,background); C2D_SceneBegin(live_bottom); lower_screen();
    C3D_FrameEnd(0);
    return true;
}

int main(void) {
    return link_mode();
}
