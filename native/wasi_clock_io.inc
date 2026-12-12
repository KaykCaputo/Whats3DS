static bool fits(wasmMemory *mem, U32 offset, U64 size) {
    return offset <= mem->size && size <= mem->size - offset;
}

static U32 empty_list(wasmModuleInstance *i, U32 count, U32 size) {
    wasmMemory *mem = wasiMemory(i);
    if (!fits(mem, count, 4) || !fits(mem, size, 4))
        return WASI_ERRNO_FAULT;
    i32_store(mem, count, 0);
    i32_store(mem, size, 0);
    return 0;
}

U32 WASI(14_argsX5FsizesX5Fget)(wasmModuleInstance *i, U32 count, U32 size) {
    return empty_list(i, count, size);
}

U32 WASI(17_environX5FsizesX5Fget)(wasmModuleInstance *i, U32 count, U32 size) {
#ifdef LINK_SESSION
    wasmMemory *m=wasiMemory(i);
    if(!fits(m,count,4)||!fits(m,size,4))return WASI_ERRNO_FAULT;
    i32_store(m,count,1);i32_store(m,size,sizeof(link_env));return 0;
#else
    return empty_list(i, count, size);
#endif
}

U32 WASI(8_argsX5Fget)(wasmModuleInstance *i, U32 a, U32 b) {
    return 0; /* The diagnostic has no arguments. */
}

U32 WASI(11_environX5Fget)(wasmModuleInstance *i, U32 a, U32 b) {
#ifdef LINK_SESSION
    wasmMemory *m=wasiMemory(i);
    if(!fits(m,a,4)||!fits(m,b,sizeof(link_env)))return WASI_ERRNO_FAULT;
    i32_store(m,a,b);memcpy(m->data+b,link_env,sizeof(link_env));
#endif
    return 0;
}

void WASI(9_procX5Fexit)(wasmModuleInstance *i, U32 code) {
    wasi_exit(code);
}

static bool now_ns(U32 id, U64 *out) {
#ifdef __3DS__
    if (id == 0) { *out=(osGetTime()-2208988800000ULL)*1000000ULL; return true; }
    if (id != 1) return false;
    U64 ticks=svcGetSystemTick();
    *out=(ticks/SYSCLOCK_ARM11)*1000000000ULL+(ticks%SYSCLOCK_ARM11)*1000000000ULL/SYSCLOCK_ARM11;
    return true;
#else
    struct timespec now;
    if (id > 1 || clock_gettime(id == 0 ? CLOCK_REALTIME : CLOCK_MONOTONIC, &now))
        return false;
    *out = (U64)now.tv_sec * 1000000000ULL + now.tv_nsec;
    return true;
#endif
}

U32 WASI(14_clockX5FtimeX5Fget)(wasmModuleInstance *i, U32 id, U64 precision, U32 result) {
    wasmMemory *mem = wasiMemory(i);
    U64 now;
    if (!fits(mem, result, 8))
        return WASI_ERRNO_FAULT;
    if (!now_ns(id, &now))
        return WASI_ERRNO_INVAL;
    i64_store(mem, result, now);
    return 0;
}

U32 WASI(11_schedX5Fyield)(wasmModuleInstance *i) {
    struct timespec delay = {0, 1000};
    nanosleep(&delay, NULL);
    return 0;
}

U32 WASI(10_randomX5Fget)(wasmModuleInstance *i, U32 offset, U32 length) {
    wasmMemory *mem = wasiMemory(i);
    if (!fits(mem, offset, length))
        return WASI_ERRNO_FAULT;
    if (!length)
        return 0;
#ifdef __3DS__
    while (length) {
        U32 n = length > 256 ? 256 : length;
        if (R_FAILED(sslcGenerateRandomData(mem->data + offset, n))) return WASI_ERRNO_IO;
        offset += n;
        length -= n;
    }
#else
    while (length) {
        ssize_t count = getrandom(mem->data + offset, length, 0);
        if (count < 0 && errno == EINTR)
            continue;
        if (count <= 0)
            return WASI_ERRNO_IO;
        offset += count;
        length -= count;
    }
#endif
    return 0;
}

U32 WASI(8_fdX5Fwrite)(wasmModuleInstance *i, U32 fd, U32 vec, U32 count, U32 result) {
    wasmMemory *mem = wasiMemory(i);
    FILE *stream = fd == 1 ? stdout : fd == 2 ? stderr : NULL;
    if (!stream)
        return WASI_ERRNO_BADF;
    if (!fits(mem, vec, (U64)count * 8) || !fits(mem, result, 4))
        return WASI_ERRNO_FAULT;
    U32 written = 0;
    for (U32 n = 0; n < count; ++n) {
        U32 offset = i32_load(mem, vec + n * 8);
        U32 size = i32_load(mem, vec + n * 8 + 4);
        if (!fits(mem, offset, size) || size > UINT32_MAX - written)
            return WASI_ERRNO_FAULT;
#ifdef LINK_SESSION
        if (fd == 2) link_record_stderr(mem->data + offset, size);
        else diagnostic_write(mem->data + offset, size);
        written += size;
#else
        size_t done = fwrite(mem->data + offset, 1, size, stream);
        written += done;
        if (done != size)
            break;
#endif
    }
    i32_store(mem, result, written);
#ifdef LINK_SESSION
    return 0;
#else
    return fflush(stream) || ferror(stream) ? WASI_ERRNO_IO : 0;
#endif
}

U32 WASI(7_fdX5Fread)(wasmModuleInstance *i, U32 fd, U32 vec, U32 count, U32 result) {
    return WASI_ERRNO_NOSYS;
}

U32 WASI(8_fdX5Fclose)(wasmModuleInstance *i, U32 fd) {
    return WASI_ERRNO_NOSYS;
}

U32 WASI(13_fdX5FfdstatX5Fget)(wasmModuleInstance *i, U32 fd, U32 result) {
    wasmMemory *mem = wasiMemory(i);
    if (fd > 2)
        return WASI_ERRNO_BADF;
    if (!fits(mem, result, 24))
        return WASI_ERRNO_FAULT;
    memset(mem->data + result, 0, 24);
    mem->data[result] = WASI_FILE_TYPE_CHARACTER_DEVICE;
    i64_store(mem, result + 8, fd ? WASI_RIGHTS_FD_WRITE : 0);
    return 0;
}

U32 WASI(19_fdX5FfdstatX5FsetX5Fflags)(wasmModuleInstance *i, U32 fd, U32 flags) {
    return WASI_ERRNO_NOSYS;
}

U32 WASI(14_fdX5FprestatX5Fget)(wasmModuleInstance *i, U32 fd, U32 result) {
    return WASI_ERRNO_BADF;
}

U32 WASI(19_fdX5FprestatX5FdirX5Fname)(wasmModuleInstance *i, U32 fd, U32 path, U32 length) {
    return WASI_ERRNO_BADF;
}

U32 WASI(11_pollX5Foneoff)(wasmModuleInstance *i, U32 input, U32 output, U32 count, U32 result) {
    wasmMemory *mem = wasiMemory(i);
    if (!count)
        return WASI_ERRNO_INVAL;
    if (!fits(mem, input, (U64)count * 48) ||
        !fits(mem, output, (U64)count * 32) || !fits(mem, result, 4))
        return WASI_ERRNO_FAULT;

    /* Only timer subscriptions are supported by this diagnostic. */
    if (count != 1 || mem->data[input + 8] != 0) {
#ifdef LINK_SESSION
        link_diagnostic("Unsupported WASI poll: count=%u type=%u\n", count, mem->data[input + 8]);
#endif
        return WASI_ERRNO_NOSYS;
    }
    U32 clock = i32_load(mem, input + 16);
    U64 timeout = i64_load(mem, input + 24);
    U32 flags = i32_load(mem, input + 40) & 0xffff;
    U64 now;
    if (flags > 1 || !now_ns(clock, &now))
        return WASI_ERRNO_INVAL;
    U64 delay = flags ? (timeout > now ? timeout - now : 0) : timeout;
#ifdef LINK_SESSION
    link_wait(delay);
#else
    struct timespec wait = {delay / 1000000000ULL, delay % 1000000000ULL};
    while (nanosleep(&wait, &wait)) {
        if (errno != EINTR)
            return WASI_ERRNO_IO;
    }
#endif
    U64 userdata = i64_load(mem, input);
    memset(mem->data + output, 0, 32);
    i64_store(mem, output, userdata);
    i32_store(mem, result, 1);
    return 0;
}

