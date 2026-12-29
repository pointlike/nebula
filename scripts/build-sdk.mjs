import { copyFileSync, rmSync, writeFileSync } from "node:fs"
import ts from "typescript"
import pkg from "../package.json" with { type: "json" }

function fail(diagnostics) {
  console.error(ts.formatDiagnostics(diagnostics, ts.createCompilerHost({})))
  process.exit(1)
}

// Keep the repository's self-references pointing at source. Compile just the
// public entry points and their shared transitive dependencies into a package.
const { options, errors } = ts.getParsedCommandLineOfConfigFile("tsconfig.json", {
  rootDir: ".",
  outDir: "dist",
  noEmit: false,
  noEmitOnError: true,
  declaration: true,
  rewriteRelativeImportExtensions: true,
}, { ...ts.sys, onUnRecoverableConfigFileDiagnostic: error => fail([error]) })
if (errors.length) fail(errors)

rmSync(options.outDir, { recursive: true, force: true })
const program = ts.createProgram(Object.values(pkg.exports), options)
const { diagnostics } = program.emit(undefined, (path, text) => {
  // TS 5.9 rewrites JS imports but leaves .ts specifiers in declarations.
  // Use its scanner to cover re-exports and import("...") types, not JSDoc.
  if (path.endsWith(".d.ts")) {
    for (const { fileName, pos } of ts.preProcessFile(text).importedFiles) {
      if (!fileName.startsWith(".") || !fileName.endsWith(".ts")) continue
      const start = pos + 1 // past the opening quote; .js and .ts have equal length
      text = text.slice(0, start) + fileName.slice(0, -3) + ".js" + text.slice(start + fileName.length)
    }
  }
  ts.sys.writeFile(path, text)
})
if (diagnostics.length) fail(diagnostics)

const exports = Object.fromEntries(Object.entries(pkg.exports).map(([key, source]) => [
  key, { types: source.replace(/\.ts$/, ".d.ts"), default: source.replace(/\.ts$/, ".js") },
]))
const { name, version, license, type, engines } = pkg
const manifest = {
  name, version, license, type, engines, types: exports["."].types, exports,
  description: "Typed pipelines, simulation and event producers for Nebula",
}
writeFileSync("dist/package.json", JSON.stringify(manifest, null, 2) + "\n")
copyFileSync("sdk/README.md", "dist/README.md")
copyFileSync("LICENSE", "dist/LICENSE")
