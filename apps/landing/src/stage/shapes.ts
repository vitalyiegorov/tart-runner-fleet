/** The illustrative host the page draws: one unit on the mat is one CPU, or two GiB. */
export const HOST = { cpu: 12, memory: 24, slots: 4 } as const;
export const GIB_PER_UNIT = 2;

export interface Shape {
    readonly label: string;
    readonly name: string;
    readonly cpu: number;
    readonly memory: number;
    readonly isMac: boolean;
}

const shape = (platform: string, cpu: number, memory: number): Shape => ({
    label: `trf-${platform}-${cpu}x${memory}`,
    name: `${cpu}×${memory}`,
    cpu,
    memory,
    isMac: platform.startsWith('macos')
});

/** Every shape is one the repository's own label table lists. */
export const SHAPES = {
    tiny: shape('linux-arm64', 1, 2),
    small: shape('linux-arm64', 2, 4),
    memory: shape('linux-arm64', 2, 8),
    medium: shape('linux-arm64', 4, 8),
    large: shape('linux-arm64', 6, 12),
    giant: shape('linux-arm64', 8, 16),
    mac: shape('macos-arm64', 6, 12),
    test: shape('macos-arm64', 4, 7)
} as const;

export const SHAPE_LIST: readonly Shape[] = Object.values(SHAPES);
