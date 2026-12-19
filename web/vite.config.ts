import { sveltekit } from '@sveltejs/kit/vite';
import { defineConfig } from 'vite';

export default defineConfig({
	plugins: [sveltekit()],
	server: {
		host: '127.0.0.1',
		port: 5173,
		proxy: {
			'/api': { target: 'http://127.0.0.1:8000', changeOrigin: false },
			'/auth': { target: 'http://127.0.0.1:8000', changeOrigin: false },
			'/mcp': { target: 'http://127.0.0.1:8000', changeOrigin: false },
			'/.well-known': { target: 'http://127.0.0.1:8000', changeOrigin: false },
			'/authorize': { target: 'http://127.0.0.1:8000', changeOrigin: false },
			'/token': { target: 'http://127.0.0.1:8000', changeOrigin: false },
			'/register': { target: 'http://127.0.0.1:8000', changeOrigin: false },
			'/healthz': { target: 'http://127.0.0.1:8000', changeOrigin: false }
		}
	}
});
