import { fileURLToPath } from "node:url";
import { sveltekit } from "@sveltejs/kit/vite";
import tailwindcss from "@tailwindcss/vite";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [tailwindcss(), sveltekit()],
  resolve: {
    alias: [
      {
        find: "@bufbuild/protobuf/codegenv2",
        replacement: fileURLToPath(
          new URL("./node_modules/@bufbuild/protobuf/dist/esm/codegenv2/index.js", import.meta.url),
        ),
      },
      {
        find: "@bufbuild/protobuf/wkt",
        replacement: fileURLToPath(
          new URL("./node_modules/@bufbuild/protobuf/dist/esm/wkt/index.js", import.meta.url),
        ),
      },
      {
        find: /^@bufbuild\/protobuf$/,
        replacement: fileURLToPath(
          new URL("./node_modules/@bufbuild/protobuf/dist/esm/index.js", import.meta.url),
        ),
      },
    ],
  },
  server: {
    port: 5173,
    strictPort: true,
    fs: {
      allow: [".."],
    },
    proxy: {
      "^/ygg\\.": {
        target: "http://127.0.0.1:8080",
        changeOrigin: true,
      },
      "/api": {
        target: "http://127.0.0.1:8080",
        changeOrigin: true,
      },
      "/healthz": {
        target: "http://127.0.0.1:8080",
        changeOrigin: true,
      },
      "/readyz": {
        target: "http://127.0.0.1:8080",
        changeOrigin: true,
      },
      "/metrics": {
        target: "http://127.0.0.1:8080",
        changeOrigin: true,
      },
    },
  },
});
