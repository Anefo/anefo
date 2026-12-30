// Runs inside of every Node program that our script starts, before its own code. It does
// something only in the bundler. When that has made the JavaScript of the app, it makes the
// same once more for us, with a source map, which lists the files. The app itself needs the
// first one, because a map changes the result.
'use strict';
const { spawnSync } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');
const { isMainThread } = require('node:worker_threads');

// Copies from the start, because the code of the project can change all of these.
const { REBUNDLE_LISTEN: folder, REBUNDLE_OUTER: outer, ...env } = process.env;
const args = process.argv.slice(1);
const cwd = process.cwd();

if (folder && isMainThread && has('--bundle-output')) listenToBundler();

function listenToBundler() {
  const own = fs.mkdtempSync(path.join(folder, 'bundle-'));
  const inner = path.join(own, 'inner');
  // A program such as npx starts another one with the same options. The inner one tells us
  // that it is the real bundler, and then there is nothing left to do here.
  process.env.REBUNDLE_OUTER = inner;
  process.on('exit', code => {
    if (outer) fs.writeFileSync(outer, '');
    if (fs.existsSync(inner)) {
      fs.rmSync(own, { recursive: true });
      return;
    }
    if (code !== 0) return;
    let again = args.filter(arg => arg !== '--reset-cache'); // the first one has just filled it
    for (const name of ['--bundle-output', '--assets-dest', '--asset-catalog-dest', '--sourcemap-output', '--sourcemap-sources-root']) {
      again = without(again, name);
    }
    again.push('--bundle-output', path.join(own, 'js'), '--assets-dest', path.join(own, 'assets'), '--sourcemap-output', path.join(own, 'map'));
    const done = spawnSync(process.execPath, [...process.execArgv, ...again], { cwd, env, stdio: ['ignore', 'inherit', 'inherit'] });
    if (done.status === 0) fs.writeFileSync(path.join(own, 'entry'), path.resolve(cwd, value('--entry-file') ?? ''));
  });
}

// The options are "--name value" or "--name=value".
function has(name) {
  return args.some(arg => arg === name || arg.startsWith(name + '='));
}

function value(name) {
  const at = args.indexOf(name);
  return at >= 0 ? args[at + 1] : args.find(arg => arg.startsWith(name + '='))?.slice(name.length + 1);
}

function without(list, name) {
  return list.filter((arg, i) => arg !== name && list[i - 1] !== name && !arg.startsWith(name + '='));
}
