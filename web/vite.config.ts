import { defineConfig } from "vite"
import solid from "@solidjs/vite-plugin"
import { readFileSync } from "node:fs"

const backend = "http://127.0.0.1:7331"

export default defineConfig({
  plugins: [
    solid(),
    {
      name: "inter-license",
      generateBundle() {
        this.emitFile({
          type: "asset",
          fileName: "inter-license.txt",
          source: readFileSync(new URL("./node_modules/@fontsource-variable/inter/LICENSE", import.meta.url)),
        })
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
