#pragma once
#include "emoji_codes.h"
extern const uint8_t whats_emoji_atlas[];
static C3D_Tex emoji_tex;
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
static int emoji_index(unsigned c) {
    size_t lo=0,hi=sizeof emoji_codes/sizeof *emoji_codes;
    while(lo<hi){size_t mid=(lo+hi)/2;if(emoji_codes[mid]<c)lo=mid+1;else hi=mid;}
    return lo<sizeof emoji_codes/sizeof *emoji_codes && emoji_codes[lo]==c?(int)lo:-1;
}
static void emoji_open(void) {
    emoji_ready=C3D_TexInit(&emoji_tex,256,256,GPU_RGBA8);
    if(emoji_ready){memcpy(emoji_tex.data,whats_emoji_atlas,256*256*4);C3D_TexFlush(&emoji_tex);C3D_TexSetFilter(&emoji_tex,GPU_LINEAR,GPU_LINEAR);}
}
static void emoji_close(void){if(emoji_ready)C3D_TexDelete(&emoji_tex);emoji_ready=false;}
static void emoji_draw(int index,float x,float y,float size) {
    // Citro2D copies UVs into its draw buffer during C2D_DrawImageAt.
    float u=(index%16)/16.0f,v=1.0f-(index/16)/16.0f;
    Tex3DS_SubTexture sub={.width=16,.height=16,.left=u,.right=u+1.0f/16,.top=v,.bottom=v-1.0f/16};
    C2D_Image image={&emoji_tex,&sub};
    C2D_DrawImageAt(image,x,y,0,NULL,size,size);
}
