import { defineConfig } from "vite";
export default defineConfig({
  base: "/dashboard/",
  build: { outDir: "../internal/dashboard/dist", emptyOutDir: true, target: "es2022", assetsInlineLimit: 0 },
});
