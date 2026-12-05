import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// 开发与预览时把 /api 转给本机 Go 控制面（gpufleet serve，默认 127.0.0.1:8090）。
const api = {
  "/api": {
    target: process.env.GPUFLEET_API ?? "http://127.0.0.1:8090",
    changeOrigin: false,
  },
};

export default defineConfig({
  plugins: [react()],
  server: { proxy: api },
  preview: { proxy: api },
  build: { target: "es2022", chunkSizeWarningLimit: 600 },
});
