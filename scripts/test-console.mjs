// Run console logic under WASI. Fail if a test unexpectedly touches 3DS hardware.
import { readFile } from 'node:fs/promises';
import { WASI } from 'node:wasi';

const [, , binary, ...args] = process.argv;
const wasi = new WASI({ version: 'preview1', args: [binary, ...args] });
const module = await WebAssembly.compile(await readFile(binary));
const ctr = {};
for (const { module: namespace, name } of WebAssembly.Module.imports(module)) {
  if (namespace === 'ctr') {
    ctr[name] = () => { throw new Error('Unexpected console call: ' + name); };
  }
}
const instance = await WebAssembly.instantiate(module, { ...wasi.getImportObject(), ctr });
process.exitCode = wasi.start(instance);
