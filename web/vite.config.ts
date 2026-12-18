import { defineConfig } from "vite"
import solid from "@solidjs/vite-plugin"
import { readFileSync } from "node:fs"

const backend = "http://127.0.0.1:7331"

export default defineConfig({
  plugins: [
    solid(),
    {
      name: "font-licenses",
      generateBundle() {
        for (const [fileName, path] of [
          ["inter-license.txt", "./node_modules/@fontsource-variable/inter/LICENSE"],
          ["jetbrains-mono-license.txt", "./fonts/JetBrainsMono-OFL.txt"],
        ]) {
          this.emitFile({ type: "asset", fileName, source: readFileSync(new URL(path, import.meta.url)) })
        }
      },
    },
  ],
  build: {
    outDir: "../internal/dashboard/dist",
    emptyOutDir: true,
    license: { fileName: "licenses.md" },
  },
  server: { proxy: { "/api": backend, "/auth": backend } },
})
