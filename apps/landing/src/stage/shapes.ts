/** The illustrative host the page draws: one unit on the mat is one CPU, or two GiB. */
export const HOST = { cpu: 12, memory: 24, slots: 4 } as const;
export const GIB_PER_UNIT = 2;

export type Stock = 'linux' | 'mac' | 'kraft' | 'none';

/** What is printed on a sheet, and what the sheet is made of. */
export interface Sheet {
    readonly name: string;
    readonly label: string;
    readonly stock: Stock;
}

export interface Shape extends Sheet {
    readonly cpu: number;
    readonly memory: number;
}

const shape = (stock: 'linux' | 'mac', cpu: number, memory: number): Shape => ({
    label: `trf-${stock === 'mac' ? 'macos' : 'linux'}-arm64-${cpu}x${memory}`,
    name: `${cpu}×${memory}`,
    cpu,
    memory,
    stock
});

/** What is engraved on the host. */
export const MACHINE: Sheet = { name: 'your machine', label: '', stock: 'none' };

/** Every shape the story shows is one the repository's own label table lists. */
export const SHAPES = {
    tiny: shape('linux', 1, 2),
    small: shape('linux', 2, 4),
    medium: shape('linux', 4, 8),
    large: shape('linux', 6, 12),
    giant: shape('linux', 8, 16),
    mac: shape('mac', 6, 12)
} as const;

export const SHAPE_LIST: readonly Shape[] = Object.values(SHAPES);

/** Free room, printed on the mat. The two sizes below are the ones the story and the opening queue show. */
export const freeSheet = (cpu: number, memory: number): Sheet => ({ name: `${cpu}×${memory}`, label: 'free', stock: 'none' });
export const FREE_SHEETS: readonly Sheet[] = [freeSheet(4, 8), freeSheet(8, 16)];

const step = (from: number, to: number, amount: number): number => (Math.abs(to - from) < 0.01 ? to : from + (to - from) * amount);

/** `from` on its way to `to`. The print changes at once, the paper follows. */
export const grow = (from: Shape, to: Shape, amount: number): Shape => ({
    ...to,
    cpu: step(from.cpu, to.cpu, amount),
    memory: step(from.memory, to.memory, amount)
});

/** The sizes the reader can order in the playable scene. */
export const CPU_CHOICES = [1, 2, 4, 6, 8, 10, 12] as const;
export const MEMORY_CHOICES = [2, 4, 8, 12, 16, 20, 24] as const;

export const declareShape = (cpu: number, memory: number): Shape => shape('linux', cpu, memory);
