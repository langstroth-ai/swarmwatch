import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

// During `npm run dev` the API is proxied to a local `swarmwatch serve`.
export default defineConfig({
  plugins: [react()],
  build: { outDir: "dist", emptyOutDir: true },
  server: { proxy: { "/api": "http://127.0.0.1:7317" } },
  // css.include lets palette.test.ts read the design tokens from styles.css.
  test: { environment: "jsdom", globals: true, css: { include: /styles\.css/ } },
});
