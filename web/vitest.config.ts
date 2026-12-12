import { defineConfig } from "vitest/config";
import { svelte } from "@sveltejs/vite-plugin-svelte";

export default defineConfig({
  plugins: [svelte()],
  resolve: {
    conditions: ["browser"],
  },
  test: {
    css: { include: [/\/src\/app\.css\?raw$/] },
    environment: "jsdom",
    pool: "threads",
    globals: false,
    include: ["src/**/*.test.ts"],
  },
});
