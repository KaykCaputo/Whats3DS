#include "lid.h"
#include "video.h"
#include <stdatomic.h>
#include "language.h"
#ifdef __3DS__
#include "bridge.h"
#include <3ds.h>
#endif
#include <stdio.h>
#include <string.h>

enum { MAX_ALERTS = 8, TITLE_UNITS = 32, MESSAGE_UNITS = 128, LED_FRAMES = 32 };
static const char path[] = "sdmc:/3ds/whats3ds/alerts.txt";

static atomic_bool closed;
static atomic_uint preferences, services;
static bool started, awake, dark, low_battery, network_locked, led_on;
static bool have_ptmu, have_ptm_sysm, led_works;
static u64 poll_at, battery_at, led_at;
static u32 alerted[MAX_ALERTS];
static u64 published[MAX_ALERTS];
static unsigned alerts;

void lid_load(void) {
    preferences = ALERT_NEWS | ALERT_LED;
    FILE *file = fopen(path, "r");
    if (!file) return;
    char value[8];
    if (fgets(value, sizeof value, file)) {
        if (!strcmp(value,"on")) preferences |= ALERT_CLOSED;
        else if (value[0]=='v' && value[1]=='2' && value[2]==' ') {
            unsigned flags;
            if (sscanf(value+3,"%u",&flags)==1 && flags<32 && (flags&ALERT_MODE)!=3)
                preferences=flags;
        }
    }
    fclose(file);
}

unsigned lid_settings(void) { return preferences; }
unsigned lid_services(void) { return services; }

unsigned lid_notify_flags(void) {
    unsigned flags = preferences;
    unsigned mode = closed ? ALERT_CLOSED : ALERT_OPEN;
    if (!started || (flags & ALERT_MODE) != mode || !(flags & services & (ALERT_LED|ALERT_NEWS))) return 0;
    return 1 | ((flags & ALERT_TEXT) && (flags & ALERT_NEWS) ? 2 : 0);
}
bool lid_is_closed(void) { return closed; }

bool lid_save_alerts(unsigned flags) {
    FILE *file = fopen(path, "w");
    if (!file) return false;
    const bool written = fprintf(file,"v2 %u",flags) >= 0;
    if (fclose(file) != 0 || !written) return false;
    preferences = flags;
    return true;
}

static void backlights(bool on) {
    if (dark == !on) return;
    const Result opened = gspLcdInit();
    Result result = opened;
    if (R_SUCCEEDED(opened)) {
        result = on ? GSPLCD_PowerOnBacklight(GSPLCD_SCREEN_BOTH) : GSPLCD_PowerOffBacklight(GSPLCD_SCREEN_BOTH);
        gspLcdExit();
    }
    if (R_SUCCEEDED(result)) dark = !on;
    else link_diagnostic("Lid: backlight on=%u failed: 0x%08x\n", (unsigned)on, (unsigned)result);
}

// PTMSYSM:SetInfoLEDPattern takes a complete pattern: four animation bytes and
// 32 frames for each color. The frame length must never be zero.
static void light(bool on) {
    if (!have_ptm_sysm || !led_works || (!on && !led_on)) return;
    struct {
        u8 frame_ticks, fade_ticks, last_repeats, unused;
        u8 red[LED_FRAMES], green[LED_FRAMES], blue[LED_FRAMES];
    } pattern;
    _Static_assert(sizeof pattern == 25 * sizeof(u32), "LED pattern must fill the command");
    memset(&pattern, 0, sizeof pattern);
    pattern.frame_ticks = 63; // 512 ticks per second: one frame is 1/8 s.
    pattern.fade_ticks = 63;
    if (on) {
        static const u8 frames[] = {1, 2, 6, 7};
        for (size_t i = 0; i < sizeof frames; ++i) {
            pattern.green[frames[i]] = 255;
        }
    }
    u32 *command = getThreadCommandBuffer();
    command[0] = IPC_MakeHeader(0x801, 25, 0);
    memcpy(&command[1], &pattern, sizeof pattern);
    Result result = svcSendSyncRequest(*ptmSysmGetSessionHandle());
    if (R_SUCCEEDED(result)) result = (Result)command[1];
    if (R_FAILED(result)) {
        link_diagnostic("Lid: LED failed: 0x%08x\n", (unsigned)result);
        led_works = false;
        services &= ~ALERT_LED;
        return;
    }
    led_on = on;
}

static void reserve_network(bool on) {
    if (on == network_locked) return;
    if (!on) {
        NDMU_UnlockState();
        NDMU_LeaveExclusiveState();
        ndmuExit();
        network_locked = false;
        return;
    }
    Result result = ndmuInit();
    if (R_FAILED(result)) return;
    result = NDMU_EnterExclusiveState(NDM_EXCLUSIVE_STATE_INFRASTRUCTURE);
    if (R_SUCCEEDED(result)) {
        result = NDMU_LockState();
        if (R_FAILED(result)) NDMU_LeaveExclusiveState();
    }
    network_locked = R_SUCCEEDED(result);
    if (!network_locked) {
        ndmuExit();
        link_diagnostic("Lid: network reservation failed: 0x%08x\n", (unsigned)result);
    }
}

static bool battery_is_low(void) {
    u8 level = 5, charging = 0;
    if (R_FAILED(PTMU_GetBatteryLevel(&level)) || R_FAILED(PTMU_GetBatteryChargeState(&charging))) return true;
    return level <= 2 && !charging;
}

static void set_closed(bool on) {
    if (on == closed) return;
    u8 level = 0;
    PTMU_GetBatteryLevel(&level);
    link_diagnostic("Lid: closed=%u battery=%u alerts=%u\n", (unsigned)on, level, alerts);
    alerts = 0;
    led_at = 0;
    if (on) {
        closed = true;
        link_video_pause();
        backlights(false);
        reserve_network(true);
    } else {
        light(false);
        reserve_network(false);
        backlights(true);
        closed = false;
    }
}

void lid_start(void) {
    if (started) return;
    started = true;
    awake = low_battery = false;
    closed = dark = led_on = false;
    alerts = 0;
    poll_at = battery_at = 0;
    have_ptmu = R_SUCCEEDED(ptmuInit());
    led_works = have_ptm_sysm = R_SUCCEEDED(ptmSysmInit());
    bool news = R_SUCCEEDED(newsInit());
    if (news) newsExit();
    services = (have_ptmu ? ALERT_CLOSED : 0) | (led_works ? ALERT_LED : 0) | (news ? ALERT_NEWS : 0);
    led_at = 0;
    link_diagnostic("Lid: services ptmu=%u led=%u alerts=%u\n", (unsigned)have_ptmu, (unsigned)have_ptm_sysm, (unsigned)preferences);
}

void lid_poll(void) {
    if (!started) return;
    const u64 now = osGetTime();
    if (now < poll_at) return;
    poll_at = now + 200;
    if (have_ptmu && now >= battery_at) {
        battery_at = now + 30000;
        low_battery = battery_is_low();
    }
    unsigned flags = preferences;
    if (led_on && (!(flags & ALERT_LED) || !(flags & ALERT_MODE) || now >= led_at)) light(false);
    u8 open = 1;
    const bool stay = (flags & ALERT_MODE)==ALERT_CLOSED && (flags & services & (ALERT_NEWS|ALERT_LED)) &&
                      have_ptmu && !low_battery && R_SUCCEEDED(PTMU_GetShellState(&open));
    if (!stay) {
        set_closed(false);
    }
    if (stay != awake) {
        awake = stay;
        if (!stay) reserve_network(false);
        aptSetSleepAllowed(!stay);
        link_diagnostic("Lid: stay awake=%u low battery=%u\n", (unsigned)stay, (unsigned)low_battery);
    }
    if (!stay) return;
    set_closed(!open);
    if (closed) backlights(false);
}

void lid_suspend(void) {
    if (!started) return;
    set_closed(false);
    light(false);
    reserve_network(false);
    backlights(true);
    battery_at = poll_at = 0;
}

void lid_stop(void) {
    if (!started) return;
    set_closed(false);
    reserve_network(false);
    light(false);
    if (awake) aptSetSleepAllowed(true);
    awake = false;
    if (have_ptm_sysm) ptmSysmExit();
    if (have_ptmu) ptmuExit();
    have_ptm_sysm = have_ptmu = started = false;
}

static size_t utf16(u16 *out, size_t limit, const char *text, size_t len) {
    size_t n = 0;
    const u8 *p = (const u8 *)text, *end = p + len;
    while (p < end && *p && n + 1 < limit) {
        u32 code;
        const ssize_t used = decode_utf8(&code, p);
        if (used <= 0 || used > end - p) { ++p; continue; }
        p += used;
        if (code > 0xffff || code == 0xfe0f || code == 0x200d || (code < 0x20 && code != '\n')) continue;
        if (code == ' ' && !n) continue;
        out[n++] = (u16)code;
    }
    out[n] = 0;
    return n;
}

unsigned lid_notify(const char *name, size_t len, unsigned hash, unsigned unread,
                    const char *preview, size_t size) {
    if (!lid_notify_flags() || !unread) return 0;
    unsigned flags = preferences;
    u64 now = osGetTime();
    for (unsigned i=0; i<alerts;) {
        if (now-published[i] >= 60000) {
            alerted[i]=alerted[--alerts];
            published[i]=published[alerts];
        } else if (alerted[i]==hash) return 0;
        else ++i;
    }
    if ((flags & ALERT_LED) && now>=led_at) {
        light(true);
        led_at=now+10000;
    }
    if (!(flags & ALERT_NEWS) || !(services & ALERT_NEWS) || alerts==MAX_ALERTS) return 0;
    char shown[128], body[256];
    snprintf(shown,sizeof shown,"%.*s",(int)len,name);
    name = chat_name(shown);
    u16 title[TITLE_UNITS] = {0}, message[MESSAGE_UNITS];
    size_t title_len = utf16(title,TITLE_UNITS,name,strlen(name));
    if (!title_len) title_len = utf16(title,TITLE_UNITS,"Whats3DS",8);
    if ((flags & ALERT_TEXT) && size)
        snprintf(body,sizeof body,"%s (%u)\n%.*s",tr("Unread"),unread,(int)size,preview);
    else
        snprintf(body,sizeof body,"%s (%u)\n%s",tr("Unread"),unread,tr("You have a new message. Open Whats3DS to read it."));
    size_t message_len = utf16(message,MESSAGE_UNITS,body,strlen(body));
    Result result = newsInit();
    if (R_SUCCEEDED(result)) {
        result = NEWS_AddNotification(title,title_len,message,message_len,NULL,0,false);
        newsExit();
        if (R_SUCCEEDED(result)) {
            published[alerts]=now;
            alerted[alerts++]=hash;
        }
    }
    link_diagnostic("NEWS: submitted=%u result=0x%08x\n",alerts,(unsigned)result);
    return R_SUCCEEDED(result) ? 1 : 2;
}
