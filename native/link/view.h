#pragma once
#include <stdint.h>
#include <stdbool.h>
#include <stddef.h>
enum { VIEW_ROWS = 4, VIEW_MESSAGES = 6, VIEW_MEDIA_SLOTS = 3, VIEW_STICKER_SLOTS = 6, VIEW_PREVIEW_SLOTS = VIEW_MEDIA_SLOTS + VIEW_STICKER_SLOTS, VIEW_AVATAR_STRIDE = 4801, VIEW_AVATAR_SIZE = VIEW_ROWS * VIEW_AVATAR_STRIDE, VIEW_MEDIA_SIDE = 48, VIEW_MEDIA_STRIDE = 1 + VIEW_MEDIA_SIDE*VIEW_MEDIA_SIDE*4, VIEW_ACTIVE_AVATAR_OFFSET = VIEW_AVATAR_SIZE+VIEW_PREVIEW_SLOTS*VIEW_MEDIA_STRIDE, VIEW_PHOTO_SIZE = VIEW_ACTIVE_AVATAR_OFFSET+VIEW_AVATAR_STRIDE };
enum { VIEWER_WIDTH = 400, VIEWER_HEIGHT = 240, VIEW_SENDER = 65, VIEW_QUOTE = 193, VIEW_BODY_BYTES = 513, VIEW_DRAFT = 501 };
enum { ATTACH_MENU=1, ATTACH_FILES, ATTACH_PREVIEW, ATTACH_RECORDING, ATTACH_VOICE, ATTACH_SENDING, ATTACH_STICKERS, ATTACH_CAMERA, ATTACH_SOUND };
enum {
    AUDIO_AVAILABLE=1, AUDIO_PLAYING=2, AUDIO_LOADING=4, AUDIO_MODIFIER=8,
    CAMERA_PHOTO=16, CAN_SAVE_PHOTO=32, CAMERA_FRONT=64, CAMERA_READY=128
};
enum { SEARCH_MESSAGES=0x10000000, SEARCH_PREV, SEARCH_NEXT, SEARCH_CLOSE, SEARCH_HIT };
enum { RESULTS_OPEN=8, RESULTS_PREV=16, RESULTS_NEXT=32 };
#define ATTACH_ACTION 0x1000000
#define SCROLL_CHATS 0x40000000
#define REPLY_ACTION 0x80000000u
enum { FILTER_ALL, FILTER_UNREAD, FILTER_GROUPS, FILTER_ARCHIVED, FILTER_COUNT };
enum { CHAT_ROW_HEIGHT = 36 };
enum { TEXT_EARLIER = 1, TEXT_LATER = 2, TEXT_FROM_END = 4, STICKER_PREVIOUS = 8, STICKER_NEXT = 16 };
typedef struct { char name[121], preview[121], stamp[6]; uint8_t unread, group; } LinkViewChat;
typedef struct { char body[VIEW_BODY_BYTES], sender[VIEW_SENDER], quote_author[VIEW_SENDER], quote_text[VIEW_QUOTE]; uint8_t quote_self; char stamp[6]; uint8_t mine; } LinkViewMessage;
typedef struct {
    uint8_t count, selected, filter, online, messages;
    LinkViewChat chats[VIEW_ROWS];
    LinkViewMessage history[VIEW_MESSAGES];
    char status[121], draft[VIEW_DRAFT], active_name[121];
    uint8_t active_group;
    char version[24], update_status[48];
    uint8_t can_update, video_state;
    uint8_t text_cursor[4], text_flags, attachment, media_flags, audio_progress;
    uint8_t sticker_count, sticker_focus;
} LinkView;
_Static_assert(sizeof(LinkView) == 6897, "Go/native snapshot ABI mismatch");
bool link_ui_prepare(void);
void link_ui_start(void);
void link_ui_close(void);
void link_ui_draw(const LinkView *view, const uint8_t *photos);
void link_ui_invalidate(void);
bool link_ui_release(void);
bool link_ui_deleting(int x, int y);
bool link_ui_list_open(void);
void link_ui_set_viewer(uint16_t *pixels, uint32_t width, uint32_t height);
void link_ui_set_camera_frame(const uint16_t *pixels, uint32_t width, uint32_t height);
bool link_ui_redraw(void);
uint32_t link_ui_visible_media(void);
void link_ui_busy(bool busy);
bool link_ui_editing(void);
bool link_ui_use_system_keyboard(void);
uint32_t link_ui_run_system_keyboard(void);
bool link_ui_audio_shortcut(void);
bool link_ui_scrollable(int y);
uint32_t link_ui_input(uint32_t keys,int x,int y);
size_t link_ui_draft(char *out,size_t size);
