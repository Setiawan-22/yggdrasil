import { fileURLToPath } from "node:url";
import { defineConfig } from "vitest/config";

export default defineConfig({
  resolve: {
    alias: [
      {
        find: "$lib",
        replacement: fileURLToPath(new URL("./src/lib", import.meta.url)),
      },
      {
        find: "$gen",
        replacement: fileURLToPath(new URL("../gen/ts", import.meta.url)),
      },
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
    fs: {
      allow: [".."],
    },
  },
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.ts"],
  },
});
