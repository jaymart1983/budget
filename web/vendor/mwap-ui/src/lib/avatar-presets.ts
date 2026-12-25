// Curated library of 28 locally bundled preset profile icons (zero external URLs, zero raw HTML).
// Each icon uses structured SVG vector shapes so it renders declaratively in Svelte and
// rasterizes cleanly onto a 512x512 HTML5 canvas (immune to CSP data-URL/SVG tainting issues).

export type AvatarIconCategory = 'animals' | 'nature' | 'active' | 'tech' | 'hobbies' | 'minimal';

export type SvgShape =
	| { tag: 'path'; d: string; fill?: boolean }
	| { tag: 'circle'; cx: number; cy: number; r: number; fill?: boolean }
	| { tag: 'rect'; x: number; y: number; width: number; height: number; rx?: number; fill?: boolean }
	| { tag: 'line'; x1: number; y1: number; x2: number; y2: number }
	| { tag: 'polygon'; points: string; fill?: boolean }
	| { tag: 'polyline'; points: string };

export interface AvatarPresetIcon {
	id: string;
	label: string;
	category: AvatarIconCategory;
	shapes: readonly SvgShape[];
}

export interface AvatarBgSwatch {
	id: string;
	label: string;
	bg: string;
	bgEnd: string;
	ink: string;
}

export const AVATAR_ICON_CATEGORIES: ReadonlyArray<{ id: 'all' | AvatarIconCategory; label: string }> = [
	{ id: 'all', label: 'All' },
	{ id: 'animals', label: 'Animals' },
	{ id: 'nature', label: 'Nature' },
	{ id: 'active', label: 'Active' },
	{ id: 'tech', label: 'Tech' },
	{ id: 'hobbies', label: 'Hobbies' },
	{ id: 'minimal', label: 'Minimal' }
];

// All background swatches satisfy WCAG 2.1 AA (>= 4.5:1) against #ffffff ink.
export const AVATAR_BG_SWATCHES: readonly AvatarBgSwatch[] = [
	{ id: 'teal', label: 'Teal', bg: '#0f766e', bgEnd: '#115e59', ink: '#ffffff' },
	{ id: 'blue', label: 'Blue', bg: '#1d4ed8', bgEnd: '#1e40af', ink: '#ffffff' },
	{ id: 'violet', label: 'Violet', bg: '#6d28d9', bgEnd: '#5b21b6', ink: '#ffffff' },
	{ id: 'emerald', label: 'Emerald', bg: '#047857', bgEnd: '#065f46', ink: '#ffffff' },
	{ id: 'amber', label: 'Amber', bg: '#b45309', bgEnd: '#92400e', ink: '#ffffff' },
	{ id: 'rose', label: 'Rose', bg: '#be123c', bgEnd: '#9f1239', ink: '#ffffff' },
	{ id: 'indigo', label: 'Indigo', bg: '#4338ca', bgEnd: '#3730a3', ink: '#ffffff' },
	{ id: 'slate', label: 'Slate', bg: '#334155', bgEnd: '#1e293b', ink: '#ffffff' }
];

export const AVATAR_PRESET_ICONS: readonly AvatarPresetIcon[] = [
	// --- Animals (5) ---
	{
		id: 'cat',
		label: 'Cat',
		category: 'animals',
		shapes: [
			{ tag: 'path', d: 'M5 10V4l4 3h6l4-3v6a7 7 0 0 1-14 0Z' },
			{ tag: 'circle', cx: 9.5, cy: 11.5, r: 0.9, fill: true },
			{ tag: 'circle', cx: 14.5, cy: 11.5, r: 0.9, fill: true },
			{ tag: 'path', d: 'M10.5 14.5h3L12 16l-1.5-1.5Z' }
		]
	},
	{
		id: 'dog',
		label: 'Dog',
		category: 'animals',
		shapes: [
			{ tag: 'path', d: 'M7 8a5 5 0 0 1 10 0v6a5 5 0 0 1-10 0V8Z' },
			{ tag: 'path', d: 'M7 8 4 11l1.5 3L7 12.5' },
			{ tag: 'path', d: 'M17 8l3 3-1.5 3-1.5-1.5' },
			{ tag: 'circle', cx: 10, cy: 10.5, r: 0.9, fill: true },
			{ tag: 'circle', cx: 14, cy: 10.5, r: 0.9, fill: true },
			{ tag: 'path', d: 'M10.8 14h2.4l-1.2 1.4-1.2-1.4Z' }
		]
	},
	{
		id: 'owl',
		label: 'Owl',
		category: 'animals',
		shapes: [
			{ tag: 'path', d: 'M6 9a6 6 0 0 1 12 0v5a6 6 0 0 1-12 0V9Z' },
			{ tag: 'path', d: 'M6 6l2.5 2M18 6l-2.5 2' },
			{ tag: 'circle', cx: 9.5, cy: 10.5, r: 2 },
			{ tag: 'circle', cx: 14.5, cy: 10.5, r: 2 },
			{ tag: 'polygon', points: '12,12 10.8,14 13.2,14', fill: true }
		]
	},
	{
		id: 'fox',
		label: 'Fox',
		category: 'animals',
		shapes: [
			{ tag: 'polygon', points: '4,5 9,8 15,8 20,5 18,14 12,19 6,14' },
			{ tag: 'circle', cx: 9.5, cy: 12, r: 0.9, fill: true },
			{ tag: 'circle', cx: 14.5, cy: 12, r: 0.9, fill: true },
			{ tag: 'path', d: 'M10.5 16h3' }
		]
	},
	{
		id: 'bear',
		label: 'Bear',
		category: 'animals',
		shapes: [
			{ tag: 'circle', cx: 6.5, cy: 6.5, r: 2.3 },
			{ tag: 'circle', cx: 17.5, cy: 6.5, r: 2.3 },
			{ tag: 'circle', cx: 12, cy: 13, r: 6.5 },
			{ tag: 'circle', cx: 9.7, cy: 11.5, r: 0.9, fill: true },
			{ tag: 'circle', cx: 14.3, cy: 11.5, r: 0.9, fill: true },
			{ tag: 'path', d: 'M10.2 15.2c.6.8 3 .8 3.6 0' }
		]
	},

	// --- Nature (5) ---
	{
		id: 'pine',
		label: 'Pine Tree',
		category: 'nature',
		shapes: [
			{ tag: 'polygon', points: '12,3 6,11 9.5,11 5,17 19,17 14.5,11 18,11' },
			{ tag: 'line', x1: 12, y1: 17, x2: 12, y2: 21 }
		]
	},
	{
		id: 'mountain',
		label: 'Mountain',
		category: 'nature',
		shapes: [
			{ tag: 'polygon', points: '3,19 10,6 15,15 17.5,11.5 21,19' },
			{ tag: 'polyline', points: '7.8,10.2 10,12 12.2,10.2' }
		]
	},
	{
		id: 'sun',
		label: 'Sun',
		category: 'nature',
		shapes: [
			{ tag: 'circle', cx: 12, cy: 12, r: 4 },
			{ tag: 'line', x1: 12, y1: 3, x2: 12, y2: 5.5 },
			{ tag: 'line', x1: 12, y1: 18.5, x2: 12, y2: 21 },
			{ tag: 'line', x1: 3, y1: 12, x2: 5.5, y2: 12 },
			{ tag: 'line', x1: 18.5, y1: 12, x2: 21, y2: 12 },
			{ tag: 'line', x1: 5.6, y1: 5.6, x2: 7.4, y2: 7.4 },
			{ tag: 'line', x1: 16.6, y1: 16.6, x2: 18.4, y2: 18.4 },
			{ tag: 'line', x1: 18.4, y1: 5.6, x2: 16.6, y2: 7.4 },
			{ tag: 'line', x1: 7.4, y1: 16.6, x2: 5.6, y2: 18.4 }
		]
	},
	{
		id: 'moon',
		label: 'Crescent Moon',
		category: 'nature',
		shapes: [{ tag: 'path', d: 'M18.5 14.5A7.5 7.5 0 0 1 9.5 5.5a7.5 7.5 0 1 0 9 9Z' }]
	},
	{
		id: 'leaf',
		label: 'Leaf',
		category: 'nature',
		shapes: [
			{ tag: 'path', d: 'M5 19C5 10 11 5 19 5c0 8-5 14-14 14Z' },
			{ tag: 'path', d: 'M5 19 14 10' }
		]
	},

	// --- Active & Fitness (5) ---
	{
		id: 'dumbbell',
		label: 'Dumbbell',
		category: 'active',
		shapes: [
			{ tag: 'line', x1: 8, y1: 12, x2: 16, y2: 12 },
			{ tag: 'rect', x: 5.5, y: 7.5, width: 2.5, height: 9, rx: 1 },
			{ tag: 'rect', x: 16, y: 7.5, width: 2.5, height: 9, rx: 1 },
			{ tag: 'rect', x: 3, y: 9.5, width: 2.5, height: 5, rx: 0.8 },
			{ tag: 'rect', x: 18.5, y: 9.5, width: 2.5, height: 5, rx: 0.8 }
		]
	},
	{
		id: 'bolt',
		label: 'Energy Bolt',
		category: 'active',
		shapes: [{ tag: 'polygon', points: '13,3 5,13 11,13 10,21 19,10 13,10' }]
	},
	{
		id: 'flame',
		label: 'Flame',
		category: 'active',
		shapes: [
			{ tag: 'path', d: 'M12 3c2.5 3.2 6 5.8 6 10a6 6 0 1 1-12 0c0-2.7 1.3-5.1 3-6.8.2 1.8 1.2 2.8 2 2.8 0-2.4.4-4.2 1-6Z' }
		]
	},
	{
		id: 'bicycle',
		label: 'Cycling',
		category: 'active',
		shapes: [
			{ tag: 'circle', cx: 6.5, cy: 16, r: 3.2 },
			{ tag: 'circle', cx: 17.5, cy: 16, r: 3.2 },
			{ tag: 'polyline', points: '6.5,16 10.5,9.5 16,9.5 17.5,16' },
			{ tag: 'line', x1: 10.5, y1: 9.5, x2: 12.5, y2: 16 },
			{ tag: 'line', x1: 8.5, y1: 7.5, x2: 12, y2: 7.5 }
		]
	},
	{
		id: 'heart',
		label: 'Heart Pulse',
		category: 'active',
		shapes: [
			{ tag: 'path', d: 'M12 20s-7-4.5-8.5-9A4.7 4.7 0 0 1 12 6.8 4.7 4.7 0 0 1 20.5 11C19 15.5 12 20 12 20Z' },
			{ tag: 'polyline', points: '7.5,12 10,12 11.2,9.8 12.8,14 14,12 16.5,12' }
		]
	},

	// --- Tech & Homelab (5) ---
	{
		id: 'terminal',
		label: 'Terminal',
		category: 'tech',
		shapes: [
			{ tag: 'rect', x: 3, y: 4.5, width: 18, height: 15, rx: 2.5 },
			{ tag: 'polyline', points: '7,9.5 10,12 7,14.5' },
			{ tag: 'line', x1: 12.5, y1: 14.5, x2: 16.5, y2: 14.5 }
		]
	},
	{
		id: 'server',
		label: 'Server Rack',
		category: 'tech',
		shapes: [
			{ tag: 'rect', x: 4, y: 4, width: 16, height: 6.5, rx: 1.5 },
			{ tag: 'rect', x: 4, y: 13.5, width: 16, height: 6.5, rx: 1.5 },
			{ tag: 'circle', cx: 7.5, cy: 7.25, r: 0.9, fill: true },
			{ tag: 'circle', cx: 7.5, cy: 16.75, r: 0.9, fill: true },
			{ tag: 'line', x1: 11, y1: 7.25, x2: 16.5, y2: 7.25 },
			{ tag: 'line', x1: 11, y1: 16.75, x2: 16.5, y2: 16.75 }
		]
	},
	{
		id: 'rocket',
		label: 'Rocket',
		category: 'tech',
		shapes: [
			{ tag: 'path', d: 'M14.5 9.5 20 4c-3.5 0-7 1-9.5 3.5L7 11l6 6 3.5-3.5C19 11 20 7.5 20 4' },
			{ tag: 'path', d: 'M7 11 4 12l2 2' },
			{ tag: 'path', d: 'M13 17l-1 3-2-2' },
			{ tag: 'circle', cx: 14.2, cy: 9.8, r: 1.2 }
		]
	},
	{
		id: 'cpu',
		label: 'Microchip',
		category: 'tech',
		shapes: [
			{ tag: 'rect', x: 6.5, y: 6.5, width: 11, height: 11, rx: 2 },
			{ tag: 'rect', x: 9.8, y: 9.8, width: 4.4, height: 4.4, rx: 0.6 },
			{ tag: 'line', x1: 9.5, y1: 3.5, x2: 9.5, y2: 6.5 },
			{ tag: 'line', x1: 14.5, y1: 3.5, x2: 14.5, y2: 6.5 },
			{ tag: 'line', x1: 9.5, y1: 17.5, x2: 9.5, y2: 20.5 },
			{ tag: 'line', x1: 14.5, y1: 17.5, x2: 14.5, y2: 20.5 },
			{ tag: 'line', x1: 3.5, y1: 9.5, x2: 6.5, y2: 9.5 },
			{ tag: 'line', x1: 3.5, y1: 14.5, x2: 6.5, y2: 14.5 },
			{ tag: 'line', x1: 17.5, y1: 9.5, x2: 20.5, y2: 9.5 },
			{ tag: 'line', x1: 17.5, y1: 14.5, x2: 20.5, y2: 14.5 }
		]
	},
	{
		id: 'shield',
		label: 'Shield',
		category: 'tech',
		shapes: [
			{ tag: 'path', d: 'M12 3 5 6v6c0 4.5 3 7.5 7 9 4-1.5 7-4.5 7-9V6l-7-3Z' },
			{ tag: 'polyline', points: '9,12.2 11.2,14.4 15.5,10' }
		]
	},

	// --- Hobbies (4) ---
	{
		id: 'book',
		label: 'Open Book',
		category: 'hobbies',
		shapes: [
			{ tag: 'path', d: 'M3.5 6.5h6a2.5 2.5 0 0 1 2.5 2.5v10a2 2 0 0 0-2-2h-6.5V6.5Z' },
			{ tag: 'path', d: 'M20.5 6.5h-6A2.5 2.5 0 0 0 12 9v10a2 2 0 0 1 2-2h6.5V6.5Z' }
		]
	},
	{
		id: 'music',
		label: 'Music',
		category: 'hobbies',
		shapes: [
			{ tag: 'polyline', points: '9,16.5 9,6.5 19,5 19,14.5' },
			{ tag: 'circle', cx: 6.8, cy: 17, r: 2.2 },
			{ tag: 'circle', cx: 16.8, cy: 15, r: 2.2 }
		]
	},
	{
		id: 'camera',
		label: 'Camera',
		category: 'hobbies',
		shapes: [
			{ tag: 'path', d: 'M4 8.5h3l1.5-2.5h7L17 8.5h3a1.5 1.5 0 0 1 1.5 1.5v8A1.5 1.5 0 0 1 20 19.5H4A1.5 1.5 0 0 1 2.5 18v-8A1.5 1.5 0 0 1 4 8.5Z' },
			{ tag: 'circle', cx: 12, cy: 13.8, r: 3.1 }
		]
	},
	{
		id: 'coffee',
		label: 'Coffee',
		category: 'hobbies',
		shapes: [
			{ tag: 'path', d: 'M4.5 9h11v6a4.5 4.5 0 0 1-4.5 4.5H9A4.5 4.5 0 0 1 4.5 15V9Z' },
			{ tag: 'path', d: 'M15.5 10.5H18a2.5 2.5 0 0 1 0 5h-2.5' },
			{ tag: 'line', x1: 8, y1: 4.5, x2: 8, y2: 6.5 },
			{ tag: 'line', x1: 12, y1: 4.5, x2: 12, y2: 6.5 }
		]
	},

	// --- Geometric & Minimal (4) ---
	{
		id: 'compass',
		label: 'Compass',
		category: 'minimal',
		shapes: [
			{ tag: 'circle', cx: 12, cy: 12, r: 8.5 },
			{ tag: 'polygon', points: '15.8,8.2 13.5,13.5 8.2,15.8 10.5,10.5' }
		]
	},
	{
		id: 'star',
		label: 'Star',
		category: 'minimal',
		shapes: [
			{ tag: 'polygon', points: '12,3.5 14.6,8.8 20.5,9.6 16.2,13.8 17.2,19.6 12,16.8 6.8,19.6 7.8,13.8 3.5,9.6 9.4,8.8' }
		]
	},
	{
		id: 'diamond',
		label: 'Diamond',
		category: 'minimal',
		shapes: [
			{ tag: 'polygon', points: '6.5,5 17.5,5 21,10 12,20 3,10' },
			{ tag: 'line', x1: 3, y1: 10, x2: 21, y2: 10 },
			{ tag: 'polyline', points: '9,5 12,10 15,5' }
		]
	},
	{
		id: 'globe',
		label: 'Globe',
		category: 'minimal',
		shapes: [
			{ tag: 'circle', cx: 12, cy: 12, r: 8.5 },
			{ tag: 'path', d: 'M12 3.5c2.6 2.3 4 5.3 4 8.5s-1.4 6.2-4 8.5c-2.6-2.3-4-5.3-4-8.5s1.4-6.2 4-8.5Z' },
			{ tag: 'line', x1: 3.8, y1: 12, x2: 20.2, y2: 12 }
		]
	}
];

function parsePoints(points: string): Array<[number, number]> {
	return points
		.trim()
		.split(/\s+/)
		.map((pair) => {
			const [x, y] = pair.split(',').map(Number);
			return [x, y] as [number, number];
		})
		.filter(([x, y]) => Number.isFinite(x) && Number.isFinite(y));
}

// Rasterizes a preset icon + WCAG AA background swatch cleanly onto a square canvas (e.g. 512x512).
export function renderPresetAvatarToCanvas(
	ctx: CanvasRenderingContext2D,
	size: number,
	icon: AvatarPresetIcon,
	swatch: AvatarBgSwatch
): void {
	ctx.clearRect(0, 0, size, size);

	const grad = ctx.createLinearGradient(0, 0, size, size);
	grad.addColorStop(0, swatch.bg);
	grad.addColorStop(1, swatch.bgEnd);
	ctx.fillStyle = grad;
	ctx.fillRect(0, 0, size, size);

	// Soft subtle highlight ring for depth.
	const radial = ctx.createRadialGradient(size * 0.32, size * 0.28, size * 0.04, size * 0.5, size * 0.5, size * 0.7);
	radial.addColorStop(0, 'rgba(255, 255, 255, 0.14)');
	radial.addColorStop(1, 'rgba(255, 255, 255, 0)');
	ctx.fillStyle = radial;
	ctx.fillRect(0, 0, size, size);

	const iconSize = size * 0.56;
	const scale = iconSize / 24;
	const offset = (size - iconSize) / 2;

	ctx.save();
	ctx.translate(offset, offset);
	ctx.scale(scale, scale);
	ctx.strokeStyle = swatch.ink;
	ctx.fillStyle = swatch.ink;
	ctx.lineWidth = 1.9;
	ctx.lineCap = 'round';
	ctx.lineJoin = 'round';

	for (const shape of icon.shapes) {
		switch (shape.tag) {
			case 'path': {
				const p = new Path2D(shape.d);
				if (shape.fill) ctx.fill(p);
				else ctx.stroke(p);
				break;
			}
			case 'circle': {
				ctx.beginPath();
				ctx.arc(shape.cx, shape.cy, shape.r, 0, Math.PI * 2);
				if (shape.fill) ctx.fill();
				else ctx.stroke();
				break;
			}
			case 'rect': {
				ctx.beginPath();
				const r = shape.rx ?? 0;
				if (r > 0 && typeof ctx.roundRect === 'function') {
					ctx.roundRect(shape.x, shape.y, shape.width, shape.height, r);
				} else {
					ctx.rect(shape.x, shape.y, shape.width, shape.height);
				}
				if (shape.fill) ctx.fill();
				else ctx.stroke();
				break;
			}
			case 'line': {
				ctx.beginPath();
				ctx.moveTo(shape.x1, shape.y1);
				ctx.lineTo(shape.x2, shape.y2);
				ctx.stroke();
				break;
			}
			case 'polygon': {
				const pts = parsePoints(shape.points);
				if (pts.length > 0) {
					ctx.beginPath();
					ctx.moveTo(pts[0][0], pts[0][1]);
					for (let i = 1; i < pts.length; i++) {
						ctx.lineTo(pts[i][0], pts[i][1]);
					}
					ctx.closePath();
					if (shape.fill) ctx.fill();
					else ctx.stroke();
				}
				break;
			}
			case 'polyline': {
				const pts = parsePoints(shape.points);
				if (pts.length > 0) {
					ctx.beginPath();
					ctx.moveTo(pts[0][0], pts[0][1]);
					for (let i = 1; i < pts.length; i++) {
						ctx.lineTo(pts[i][0], pts[i][1]);
					}
					ctx.stroke();
				}
				break;
			}
		}
	}

	ctx.restore();
}
