import type { Shape } from '@/stage/shapes';

/** The one line of a workflow that matters here, with the size it orders picked out. */
export const RunsOn = ({ shape }: { shape: Shape }) => {
    const isMac = shape.stock === 'mac';
    const size = `${shape.cpu}x${shape.memory}`;

    return (
        <p className="runs-on">
            <span className="runs-on-key">runs-on:</span> [self-hosted, {isMac ? 'macOS, ARM64' : 'linux-tiered'},{' '}
            <span className="runs-on-label">
                {shape.label.slice(0, -size.length)}
                <b>{shape.cpu}</b>x<b>{shape.memory}</b>
            </span>
            ]
        </p>
    );
};
