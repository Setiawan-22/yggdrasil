import adapter from "@sveltejs/adapter-static";
import { vitePreprocess } from "@sveltejs/vite-plugin-svelte";

/** @type {import('@sveltejs/kit').Config} */
const config = {
  preprocess: vitePreprocess(),
  kit: {
    adapter: adapter({
      pages: "build",
      assets: "build",
      fallback: "index.html",
      precompress: false,
      strict: false,
    }),
    alias: {
      $gen: "../gen/ts",
    },
    typescript: {
      config: (tsconfig) => {
        tsconfig.compilerOptions ??= {};
        tsconfig.compilerOptions.paths ??= {};
        tsconfig.compilerOptions.paths["@bufbuild/protobuf"] = [
          "../node_modules/@bufbuild/protobuf/dist/esm/index.d.ts",
        ];
        tsconfig.compilerOptions.paths["@bufbuild/protobuf/codegenv2"] = [
          "../node_modules/@bufbuild/protobuf/dist/esm/codegenv2/index.d.ts",
        ];
        tsconfig.compilerOptions.paths["@bufbuild/protobuf/wkt"] = [
          "../node_modules/@bufbuild/protobuf/dist/esm/wkt/index.d.ts",
        ];
        return tsconfig;
      },
    },
  },
};

export default config;
