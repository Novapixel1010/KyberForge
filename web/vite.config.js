import { defineConfig } from "vite";

// `npm run dev` proxies the API to a locally running `kyberforge serve`.
export default defineConfig({
  build: { outDir: "dist", emptyOutDir: true, assetsDir: "assets", target: "es2020" },
  server: {
    port: 5173,
    proxy: { "/api": { target: "http://127.0.0.1:8888", changeOrigin: true } },
  },
});
