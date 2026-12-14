import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// In development the Go server runs on :8099 (`remora server --demo --addr :8099`).
const target = process.env.REMORA_DEV_SERVER ?? "http://127.0.0.1:8099";

export default defineConfig({
  plugins: [react()],
  build: {
    outDir: "../internal/web/dist",
    emptyOutDir: true,
    chunkSizeWarningLimit: 900,
  },
  server: {
    port: 5173,
    proxy: {
      "/api": { target, changeOrigin: false },
      "/agent": { target },
      "/mcp": { target },
      "/install.sh": { target },
      "/install.ps1": { target },
    },
  },
  test: { environment: "node" },
});
