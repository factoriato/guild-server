import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// In development, the Vite server proxies API paths to the Compose gateway,
// so the console and the APIs share one origin (session cookies, CSRF).
const gateway = process.env.GUILD_GATEWAY_URL ?? "http://localhost:8700";

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: {
      "/squire": gateway,
      "/lantern": gateway,
      "/crossroads": gateway,
      "/relay": gateway,
    },
  },
  build: { sourcemap: true },
});
