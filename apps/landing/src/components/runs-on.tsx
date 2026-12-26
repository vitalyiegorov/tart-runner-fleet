import type { Shape } from '@/stage/shapes';

const poolOf = (shape: Shape): string => (shape.stock === 'mac' ? 'macOS, ARM64' : 'linux-tiered');

/** The same line as plain text, for the clipboard. */
export const lineFor = (shape: Shape): string => `runs-on: [self-hosted, ${poolOf(shape)}, ${shape.label}]`;

/** The one line of a workflow that matters here, with the size it orders picked out. */
export const RunsOn = ({ shape }: { shape: Shape }) => {
    const size = `${shape.cpu}x${shape.memory}`;

    return (
        <p className="runs-on">
            <span className="runs-on-pool">
                <span className="runs-on-key">runs-on:</span> [self-hosted, {poolOf(shape)},{' '}
            </span>
            <span className="runs-on-label">
                {shape.label.slice(0, -size.length)}
                <b>{shape.cpu}</b>x<b>{shape.memory}</b>
            </span>
            <span className="runs-on-pool">]</span>
        </p>
    );
};
