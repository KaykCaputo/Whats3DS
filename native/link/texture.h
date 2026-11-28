#pragma once
#include <citro2d.h>
// GPU_RGBA8 uses ABGR bytes and 8x8 Morton-tiled pixels.
static inline unsigned tiled_offset(unsigned x,unsigned y,unsigned width) {
    unsigned m=(x&1)|((y&1)<<1)|((x&2)<<1)|((y&2)<<2)|((x&4)<<2)|((y&4)<<3);
    return (((y/8)*(width/8)+x/8)*64+m)*4;
}
static inline void upload_pixels(C3D_Tex *tex,const uint8_t *src,unsigned side,bool circle,bool alpha) {
    uint8_t *pixels=tex->data;
    memset(pixels,0,(size_t)tex->width*tex->height*4);
    for (unsigned y=0;y<side;y++) for (unsigned x=0;x<side;x++) {
        int dx=(int)x*2-(int)side+1,dy=(int)y*2-(int)side+1;
        if (circle && dx*dx+dy*dy>(int)(side*side)) continue;
        unsigned at=tiled_offset(x,y,tex->width);
        const uint8_t *p=src+(alpha?4:3)*(y*side+x);
        pixels[at]=alpha?p[3]:255; pixels[at+1]=p[2]; pixels[at+2]=p[1]; pixels[at+3]=p[0];
    }
    C3D_TexFlush(tex);
}
