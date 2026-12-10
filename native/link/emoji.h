#pragma once
#include "emoji_codes.h"
enum { emoji_width=512, emoji_height=256, emoji_tile=16, emoji_columns=emoji_width/emoji_tile };
enum {
    emoji_count=sizeof emoji_keys/sizeof *emoji_keys,
    emoji_capacity=emoji_columns*(emoji_height/emoji_tile),
    emoji_block_bytes=8*8*2,
    emoji_glyph_bytes=4*emoji_block_bytes
};
static C3D_Tex emoji_tex;
static FILE *emoji_file;
static int16_t emoji_slots[emoji_count];
static unsigned emoji_used;
static bool emoji_dirty;
static bool emoji_ready;
static unsigned utf8_scalar(const char *s,size_t *n) {
    unsigned c=(unsigned char)s[0]; *n=1;
    if(c<128)return c;
    unsigned count=c>=0xf0&&c<=0xf4?4:c>=0xe0&&c<=0xef?3:c>=0xc2&&c<=0xdf?2:0;
    if(!count)return 0xfffd;
    unsigned r=c&((1u<<(7-count))-1);
    for(unsigned i=1;i<count;i++) {
        unsigned b=(unsigned char)s[i];
        if(!b || (b&0xc0)!=0x80)return 0xfffd;
        r=(r<<6)|(b&63);
    }
    *n=count;return r;
}
static int emoji_match(const char *s,size_t *length) {
    char key[emoji_key_bytes+1];
    size_t used=0, consumed=0, lo=0, hi=emoji_count;
    int match=-1;
    while(s[consumed] && used<emoji_key_bytes) {
        size_t n;
        unsigned scalar=utf8_scalar(s+consumed,&n);
        if(scalar==0xfe0f) {
            consumed+=n;
            if(match>=0 && strlen(emoji_keys[match])==used)*length=consumed;
            continue;
        }
        if(used+n>emoji_key_bytes)break;
        memcpy(key+used,s+consumed,n);
        used+=n;
        consumed+=n;
        key[used]=0;
        while(lo<hi) {
            size_t mid=(lo+hi)/2;
            if(strncmp(emoji_keys[mid],key,used)<0)lo=mid+1;
            else hi=mid;
        }
        if(lo==emoji_count || strncmp(emoji_keys[lo],key,used)!=0)break;
        if(emoji_keys[lo][used]==0) {
            match=(int)lo;
            *length=consumed;
        }
        hi=emoji_count;
    }
    return match;
}

static int emoji_token(const char *s,size_t *length) {
    unsigned scalar=utf8_scalar(s,length);
    if(!emoji_ready || (scalar<0x2000 && scalar!='#' && scalar!='*' &&
       (scalar<'0' || scalar>'9') && scalar!=0xa9 && scalar!=0xae))return -1;
    return emoji_match(s,length);
}

static void emoji_backspace(char *text) {
    char *previous=text;
    for(char *current=text;*current;) {
        previous=current;
        size_t length;
        utf8_scalar(current,&length);
        emoji_match(current,&length);
        current+=length;
    }
    *previous=0;
}

static void emoji_open(void) {
    emoji_file=fopen("romfs:/emoji.rgba4","rb");
    if(!emoji_file)return;
    emoji_ready=C3D_TexInit(&emoji_tex,emoji_width,emoji_height,GPU_RGBA4);
    if(!emoji_ready){fclose(emoji_file);emoji_file=NULL;return;}
    memset(emoji_slots,0xff,sizeof emoji_slots);
    emoji_used=0;
    emoji_dirty=false;
    C3D_TexSetFilter(&emoji_tex,GPU_LINEAR,GPU_LINEAR);
}

static void emoji_close(void) {
    if(!emoji_ready)return;
    C3D_TexDelete(&emoji_tex);
    fclose(emoji_file);
    emoji_file=NULL;
    emoji_ready=false;
}

static void emoji_begin_frame(void) {
    if(emoji_used>emoji_capacity/2) {
        memset(emoji_slots,0xff,sizeof emoji_slots);
        emoji_used=0;
    }
}

static void emoji_end_frame(void) {
    if(emoji_dirty)C3D_TexFlush(&emoji_tex);
    emoji_dirty=false;
}

static int emoji_slot(int index) {
    if(emoji_slots[index]>=0)return emoji_slots[index];
    if(emoji_used==emoji_capacity)return -1;
    uint8_t glyph[emoji_glyph_bytes];
    if(fseek(emoji_file,(long)index*emoji_glyph_bytes,SEEK_SET)!=0 ||
       fread(glyph,1,sizeof glyph,emoji_file)!=sizeof glyph)return -1;
    unsigned slot=emoji_used++;
    unsigned x=2*(slot%emoji_columns),y=2*(slot/emoji_columns);
    const unsigned stride=emoji_width/8;
    uint8_t *pixels=emoji_tex.data;
    for(unsigned row=0;row<2;row++)
        memcpy(pixels+((y+row)*stride+x)*emoji_block_bytes,
               glyph+row*2*emoji_block_bytes,2*emoji_block_bytes);
    emoji_dirty=true;
    emoji_slots[index]=(int16_t)slot;
    return (int)slot;
}

static void emoji_draw(int index,float x,float y,float size) {
    if(!emoji_ready)return;
    int slot=emoji_slot(index);
    if(slot<0)return;
    const float du=(float)emoji_tile/emoji_width,dv=(float)emoji_tile/emoji_height;
    const float u=(slot%emoji_columns)*du,v=1.0f-(slot/emoji_columns)*dv;
    Tex3DS_SubTexture sub={.width=emoji_tile,.height=emoji_tile,.left=u,.right=u+du,.top=v,.bottom=v-dv};
    C2D_Image image={&emoji_tex,&sub};
    C2D_DrawImageAt(image,x,y,0,NULL,size,size);
}
