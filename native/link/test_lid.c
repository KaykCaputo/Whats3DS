#include <stdint.h>
#include <assert.h>
#include <sys/types.h>
typedef int Result;
typedef uint64_t u64;
typedef uint32_t u32;
typedef uint16_t u16;
typedef uint8_t u8;
static int can_sleep=1,lights=1,locked=0,paused=0,led_writes,news_writes,news_result;
static u8 device_level=5,ac=0,shell=1;
static u64 now=1;
static u32 buffer[64];
#define getThreadCommandBuffer() buffer
#define IPC_MakeHeader(...) 0
#define svcSendSyncRequest(...) (led_writes++,buffer[1]=0,0)
#define PTMU_GetBatteryChargeState(x) (*(x)=ac,0)
static int PTMU_GetBatteryLevel(u8 *x){*x=device_level;return 0;}
#define PTMU_GetShellState(x) (*(x)=shell,0)
#define GSPLCD_PowerOffBacklight(...) (lights=0,0)
#define GSPLCD_PowerOnBacklight(...) (lights=1,0)
#define NDMU_EnterExclusiveState(...) 0
#define NDMU_LeaveExclusiveState()
#define NDMU_LockState() (locked=1,0)
#define NDMU_UnlockState() (locked=0)
static u16 published_message[128];
#define NEWS_AddNotification(t,n,m,k,...) (assert(n && k && t[0]=='A'),memcpy(published_message,m,(k+1)*2),news_writes++,news_result)
#define R_FAILED(x) ((x)<0)
#define R_SUCCEEDED(x) ((x)>=0)
#define aptSetSleepAllowed(x) can_sleep=(x)
#define gspLcdInit() 0
#define gspLcdExit()
#define ptmSysmInit() 0
#define ptmSysmExit()
#define ptmuInit() 0
#define ptmuExit()
#define ndmuInit() 0
#define ndmuExit()
#define newsInit() 0
#define newsExit()
static u64 osGetTime(void){return now;}
#define link_diagnostic(...) ((void)0)
static ssize_t decode_utf8(u32 *c,const u8*p){*c=*p;return 1;}

#include "lid.c"

void link_video_pause(void) { ++paused; }
const char *tr(const char *s) { return s; }
const char *chat_name(const char *s) { return s; }

static unsigned send_alert(unsigned chat) {
    return lid_notify("Ana",3,chat,3,"secret",6);
}

int main(void) {
    lid_load();
    lid_start();
    lid_poll();
    assert(can_sleep && !lid_notify_flags());
    unsigned channels = ALERT_NEWS | ALERT_LED;
    assert(lid_save_alerts(channels | ALERT_CLOSED));
    lid_load();
    assert(lid_settings()==(channels | ALERT_CLOSED));
    now+=500;
    lid_poll();
    assert(!can_sleep && lights && !locked && !send_alert(1));
    shell=0;
    now+=500;
    lid_poll();
    assert(!lights && locked && paused==1 && lid_is_closed());
    news_result=-1;
    assert(send_alert(1)==2 && led_writes==1 && !alerts && news_writes==1);
    news_result=0;
    assert(send_alert(1)==1 && alerts==1 && news_writes==2);
    assert(published_message[8]=='3' && published_message[11]=='Y');
    assert(!send_alert(1) && news_writes==2 && led_writes==1);
    assert(send_alert(2)==1 && led_writes==1);
    for(unsigned n=3;n<48;n++) send_alert(n);
    assert(alerts==8 && news_writes==9);
    now+=61000;
    lid_poll();
    assert(send_alert(1)==1 && alerts==1);
    lid_suspend();
    assert(lights && !locked && !led_on);
    device_level=2;
    now+=31000;
    lid_poll();
    assert(can_sleep && !locked);
    ac=1;
    now+=31000;
    lid_poll();
    assert(!can_sleep && locked && lid_is_closed());
    shell=1;
    now+=500;
    lid_poll();
    assert(lights && !locked && !lid_is_closed());
    assert(lid_save_alerts(ALERT_NEWS | ALERT_TEXT | ALERT_OPEN));
    now+=500;
    lid_poll();
    assert(can_sleep && lid_notify_flags()==3 && send_alert(1)==1);
    assert(published_message[11]=='s' && !led_on);
    assert(lid_save_alerts(0) && !send_alert(2));
    lid_stop();
    assert(can_sleep && lights && !locked);
}
