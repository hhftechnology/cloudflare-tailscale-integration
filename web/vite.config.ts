import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import tailwind from "@tailwindcss/vite";

export default defineConfig({
  plugins: [react(), tailwind()],
  build: {
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            { name: "react", test: /node_modules[\\/]react(-dom)?[\\/]/ },
          ],
        },
      },
    },
  },
  test: { environment: "jsdom", include: ["tests/**/*.test.ts?(x)"] },
  server: { proxy: { "/api": "http://127.0.0.1:8080" } },
});
