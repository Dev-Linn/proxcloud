// Makes @wonderwhy-er/desktop-commander 0.3.1 work with zod 4 (no zod 3 in the tree).
// usage: node patch-desktop-commander.mjs <dir of @wonderwhy-er/desktop-commander>
// Fails closed: the package version, the sha256 of each file before the edit, the single match of each edit and the
// sha256 after it are all checked; nothing is written unless every check holds. Redo it for every new release.
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';

const VERSION = '0.3.1';
const EDITS = [
  {
    // zod-to-json-schema 3.25 only reads zod 3 schemas (a zod 4 schema comes out as {"$schema": ...}, no type).
    // zod 4 writes JSON Schema itself; the override drops what zod-to-json-schema never wrote, so the 25 published
    // input schemas stay what they were: strip objects closed, passthrough as `true`, no propertyNames on records,
    // no safe-integer bounds on .int(), no regex next to format date-time.
    file: 'dist/server.js',
    before: '8772e70baa8a19b6a3799b0d012392f96b4db67149971fa6eb9453d90993eced',
    after: 'f33761c1f0cf61bc871ac16a12335235d9f428037c082e5401e968fce5dffebd',
    find: 'import { zodToJsonSchema } from "zod-to-json-schema";\n',
    replace: `import { z as zod4 } from "zod";
const zodToJsonSchema = (schema) => zod4.toJSONSchema(schema, {
    target: "draft-7", io: "input", unrepresentable: "any",
    override: ({ zodSchema, jsonSchema: j }) => {
        const type = zodSchema._zod.def.type;
        if (type === "object") {
            if (j.additionalProperties === undefined) j.additionalProperties = false;
            else if (typeof j.additionalProperties === "object" && Object.keys(j.additionalProperties).length === 0) j.additionalProperties = true;
        }
        if (type === "record") delete j.propertyNames;
        if (j.type === "integer" && j.maximum === Number.MAX_SAFE_INTEGER) delete j.maximum;
        if (j.type === "integer" && j.minimum === Number.MIN_SAFE_INTEGER) delete j.minimum;
        if (j.format === "date-time") delete j.pattern;
    },
});
`,
  },
  {
    // The unsupported-parameter warning walks zod 3's _def.typeName; zod 4 names the same kinds in _def.type.
    file: 'dist/utils/unsupportedParams.js',
    before: 'e8953050c30c181bd414705bc778fe9a60bce4eaba812e6f6e2e31fc9895de51',
    after: 'bf5f266542dd77fc6eb84ac5dc036edb1cf7fef445c358ce2c42c7d6372a65c5',
    find: 'const typeName = current._def.typeName;\n',
    replace: 'const typeName = current._def.typeName ?? { object: \'ZodObject\', optional: \'ZodOptional\', nullable: \'ZodNullable\', default: \'ZodDefault\' }[current._def.type];\n',
  },
];

const dir = process.argv[2];
const fail = (m) => { console.error(`patch-desktop-commander: ${m}`); process.exit(1); };
const sha = (s) => createHash('sha256').update(s).digest('hex');
if (!dir) fail('usage: patch-desktop-commander.mjs <package dir>');
const read = (f) => { try { return fs.readFileSync(path.join(dir, f), 'utf8'); } catch (err) { fail(`${f}: ${err.code || err.message}`); } };
const version = JSON.parse(read('package.json')).version;
if (version !== VERSION) fail(`desktop-commander is ${version}, this patch is for ${VERSION}: check the new dist and redo the patch`);
const out = [];
for (const e of EDITS) {
  const src = read(e.file);
  if (sha(src) !== e.before) fail(`${e.file}: sha256 ${sha(src)}, want ${e.before}`);
  if (src.split(e.find).length !== 2) fail(`${e.file}: the text to replace is not there exactly once`);
  const dst = src.replace(e.find, () => e.replace);
  if (sha(dst) !== e.after) fail(`${e.file}: patched sha256 ${sha(dst)}, want ${e.after}`);
  out.push([path.join(dir, e.file), dst]);
}
// Both files are written beside their targets first and then renamed, so a failure leaves no file half patched.
for (const [f, dst] of out) fs.writeFileSync(f + '.patching', dst);
for (const [f] of out) fs.renameSync(f + '.patching', f);
if (out.length) console.log(`patch-desktop-commander: ${out.length} files patched`);
