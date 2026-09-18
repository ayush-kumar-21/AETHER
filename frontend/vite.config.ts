// From `vitest/config`, not `vite`: Vitest 4 stopped augmenting Vite's own
// `UserConfig` with the `test` key, so the plain Vite `defineConfig` rejects
// the block below.
import { defineConfig } from "vitest/config";
import solid from "vite-plugin-solid";

// Declared rather than pulled in from `@types/node`. This file is the only
// thing in the project that runs outside the web view, and it reads exactly one
// environment variable; a whole ambient Node typing to describe that would be
// the largest dependency here.
declare const process: { env: Record<string, string | undefined> };

// The port is pinned because `src-tauri/tauri.conf.json` names it as `devUrl`:
// a dev server that picks its own port on a clash leaves the shell pointed at
// nothing, which shows up as a blank window rather than as an error.
const port = 1420;

export default defineConfig({
  plugins: [solid()],
  clearScreen: false,
  server: {
    port,
    strictPort: true,
    // `tauri android dev` runs the web view on the device, so the dev server
    // has to be reachable from off this machine. TAURI_DEV_HOST is what the
    // CLI sets to the LAN address it told the device to use.
    host: process.env.TAURI_DEV_HOST || "localhost",
    hmr: process.env.TAURI_DEV_HOST
      ? { protocol: "ws", host: process.env.TAURI_DEV_HOST, port: port + 1 }
      : undefined,
    watch: { ignored: ["**/src-tauri/**"] },
  },
  // The only tested module is the reply parser, which is a pure function over
  // strings. vite-plugin-solid otherwise steers Vitest at jsdom, which is a
  // browser and a dependency neither of them needs.
  test: { environment: "node", include: ["test/**/*.test.ts"] },
  // Safari 13 is the floor for the oldest WKWebView Tauri supports on macOS 11.
  build: {
    target: ["es2021", "chrome100", "safari13"],
    minify: process.env.TAURI_ENV_DEBUG ? false : "esbuild",
    sourcemap: !!process.env.TAURI_ENV_DEBUG,
  },
});
