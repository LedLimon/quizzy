import { defineConfig } from 'vite';

// Classic script with embedded artwork also works when opened directly via file://.
export default defineConfig({
  define: { 'process.env.NODE_ENV': JSON.stringify('production') },
  build: {
    cssTarget: false,
    outDir: '../prototype/assets',
    emptyOutDir: false,
    lib: {
      entry: 'prototype/main.tsx',
      formats: ['iife'],
      name: 'QuizzyDemo',
      fileName: () => 'demo.js',
      cssFileName: 'demo',
    },
  },
});
