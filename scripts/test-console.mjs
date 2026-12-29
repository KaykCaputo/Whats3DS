// Run console logic under WASI, with native calls mocked only for stress tests.
import { readFile } from 'node:fs/promises';
import { WASI } from 'node:wasi';

const [, , binary, ...args] = process.argv;
const mockHardware = process.env.WHATS3DS_TEST_HARDWARE === '1';
const env = mockHardware ? { WHATS3DS_TEST_HARDWARE: '1' } : {};
const wasi = new WASI({ version: 'preview1', args: [binary, ...args], env });
const module = await WebAssembly.compile(await readFile(binary));
const ctr = {};
let instance;
const sound = mockHardware ? await readFile(new URL('../internal/whatsapp/testdata/silence.m4a', import.meta.url)) : null;
let soundIndex = -1;
let videoState = 0;
let cameraPolls = 0;
let updateBytes = 0;
const mocks = {
  attachcmd(command) {
    if (command === 15) {
      soundIndex = 0;
      return 2;
    }
    if (command === 7 || command === 1) soundIndex = -1;
    if (soundIndex >= 0 && (command === 2 || command === 3)) soundIndex ^= 1;
    if (command === 4 || command === 11) {
      cameraPolls = 0;
      return 1;
    }
    if (command === 13) return cameraPolls++ === 0 ? 2 : 0;
    if (command === 6) return 15;
    if ([1, 2, 3, 5, 7, 8, 10, 14, 16].includes(command)) return 1;
    if (command === 12) return 2;
    throw new Error('Unexpected attachment command: ' + command);
  },
  attachread(kind, ptr, size) {
    const data = kind === 3 ? new TextEncoder().encode(soundIndex < 0 ? 'photo.jpg' : '01/V13303.m4a')
      : kind === 1 && soundIndex === 0 ? sound
      : kind >= 4 ? new Uint8Array(48 * 48 * 4)
      : kind === 1 ? Uint8Array.of(255, 216, 255, 217) : Uint8Array.of(79, 103, 103, 83);
    if (size !== 0) {
      if (size < data.length) throw new Error('Short attachment buffer');
      new Uint8Array(instance.exports.memory.buffer, ptr, data.length).set(data);
    }
    return data.length;
  },
  attachvoice(ptr, size, offset) {
    const chunk = Uint8Array.of(79, 103, 103, 83).subarray(offset, offset + size);
    new Uint8Array(instance.exports.memory.buffer, ptr, chunk.length).set(chunk);
    return chunk.length;
  },
  mediafile(op) {
    switch (op) {
      case 0x204: videoState = 0; return 0;
      case 0x206: return videoState ? 0 : -1;
      case 0x208: return videoState;
      case 0x209: return videoState = 1;
      case 0x20a: return videoState = videoState === 1 ? 2 : 1;
      default: throw new Error('Unexpected media file operation: ' + op);
    }
  },
  viewer() { return 1; },
  decodejpeg() { return (320 << 16) | 240; },
  voicebegin() { return 1; },
  voicetick() { return 51; },
  updateopen() { updateBytes = 0; return 1; },
  updatewrite(_ptr, size) { updateBytes += size; return size; },
  updateclose(verified) {
    if (verified && updateBytes !== 192 * 1024) throw new Error('Incomplete update marked verified');
    updateBytes = 0;
    return 1;
  },
};
for (const { module: namespace, name } of WebAssembly.Module.imports(module)) {
  if (namespace === 'ctr') {
    ctr[name] = (mockHardware && mocks[name]) || (() => {
      throw new Error('Unexpected console call: ' + name);
    });
  }
}
instance = await WebAssembly.instantiate(module, { ...wasi.getImportObject(), ctr });
process.exitCode = wasi.start(instance);
