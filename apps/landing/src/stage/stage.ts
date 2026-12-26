import { floorGeometry, paperGeometry, slabGeometry } from './gl/geometry';
import { lookAt, multiply, normalize, orthographic } from './gl/matrix';
import { createMesh } from './gl/mesh';
import { createProgram } from './gl/program';
import { MAX_BOXES } from './gl/shader-light';
import { PAPER_FRAGMENT, PAPER_SHADOW, PAPER_VERTEX } from './gl/shader-paper';
import { FLOOR_FRAGMENT, MACHINE_FRAGMENT, SOLID_SHADOW, SOLID_VERTEX } from './gl/shader-room';
import { printLabels, printMat } from './prints';

import type { View } from './camera';
import type { Vec3 } from './gl/matrix';
import type { Program } from './gl/program';
import type { Pose } from './job';

export interface Machine {
    readonly origin: Vec3;
    readonly graphite: number;
    readonly show: number;
}

export interface Frame {
    readonly view: View;
    readonly poses: readonly Pose[];
    readonly machines: readonly Machine[];
    /** How far the cache drawer of the second machine is pulled out, 0 to 1. */
    readonly drawer: number;
    readonly night: number;
    readonly fresh: number;
    readonly ground: Vec3;
    readonly seconds: number;
}

export interface Stage {
    readonly resize: (width: number, height: number) => void;
    readonly draw: (frame: Frame) => void;
    readonly dispose: () => void;
}

const SHADOW_SIZE = 1024;
const FLOOR_Y = -2.7;
const KEY: Vec3 = normalize([-0.62, 1, 0.28]);
export const TRAY_REACH = 5.4;
export const TRAY_REST = 3.9;

const createShadow = (gl: WebGL2RenderingContext) => {
    const texture = gl.createTexture();
    gl.bindTexture(gl.TEXTURE_2D, texture);
    gl.texStorage2D(gl.TEXTURE_2D, 1, gl.DEPTH_COMPONENT24, SHADOW_SIZE, SHADOW_SIZE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.LINEAR);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_COMPARE_MODE, gl.COMPARE_REF_TO_TEXTURE);
    const target = gl.createFramebuffer();
    gl.bindFramebuffer(gl.FRAMEBUFFER, target);
    gl.framebufferTexture2D(gl.FRAMEBUFFER, gl.DEPTH_ATTACHMENT, gl.TEXTURE_2D, texture, 0);
    gl.drawBuffers([gl.NONE]);
    gl.readBuffer(gl.NONE);
    return { target, texture };
};

const createPicture = (gl: WebGL2RenderingContext, source: HTMLCanvasElement): WebGLTexture => {
    const texture = gl.createTexture();
    gl.bindTexture(gl.TEXTURE_2D, texture);
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, source);
    gl.generateMipmap(gl.TEXTURE_2D);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR_MIPMAP_LINEAR);
    const sharper = gl.getExtension('EXT_texture_filter_anisotropic');
    if (sharper !== null) {
        gl.texParameterf(gl.TEXTURE_2D, sharper.TEXTURE_MAX_ANISOTROPY_EXT, 8);
    }
    return texture;
};

/** Packs the poses twice: per instance for the vertex shader, and as boxes for light and shade. */
const pack = (poses: readonly Pose[]) => {
    const instances = new Float32Array(MAX_BOXES * 12);
    const places = new Float32Array(MAX_BOXES * 4);
    const states = new Float32Array(MAX_BOXES * 4);
    poses.slice(0, MAX_BOXES).forEach((pose, index) => {
        const gone = 1 - pose.burn;
        const onMat = Math.max(0, 1 - Math.max(pose.y, 0) / 2.4);
        instances.set(
            [
                pose.x,
                pose.y,
                pose.z,
                pose.turn,
                pose.width,
                pose.height,
                pose.depth,
                pose.print,
                pose.fold,
                pose.glow,
                pose.burn,
                pose.tilt
            ],
            index * 12
        );
        places.set([pose.x, pose.y, pose.z, onMat], index * 4);
        states.set(
            [
                pose.width / 2,
                pose.depth / 2,
                Math.max(pose.glow, pose.burn > 0 ? 0.55 * gone * Math.min(1, pose.burn * 6) : 0),
                gone * pose.fold
            ],
            index * 4
        );
    });
    return { instances, places, states };
};

const sunFor = (center: Vec3): Float32Array =>
    multiply(orthographic(19, 1, 70), lookAt([center[0] + KEY[0] * 34, center[1] + KEY[1] * 34, center[2] + KEY[2] * 34], center));

const setRoom = (program: Program, frame: Frame, shared: Readonly<Record<string, Float32Array | readonly number[] | number>>) => {
    program.use();
    program.set('uView', frame.view.matrix);
    program.set('uEye', frame.view.eye);
    program.set('uKey', KEY);
    program.set('uNight', frame.night);
    program.set('uFresh', frame.fresh);
    program.set('uGround', frame.ground);
    program.set('uTime', frame.seconds % 1000);
    for (const [name, value] of Object.entries(shared)) {
        program.set(name, value);
    }
};

const createKit = (gl: WebGL2RenderingContext) => ({
    programs: {
        paper: createProgram(gl, PAPER_VERTEX, PAPER_FRAGMENT),
        paperShadow: createProgram(gl, PAPER_VERTEX, PAPER_SHADOW),
        machine: createProgram(gl, SOLID_VERTEX, MACHINE_FRAGMENT),
        solidShadow: createProgram(gl, SOLID_VERTEX, SOLID_SHADOW),
        floor: createProgram(gl, SOLID_VERTEX, FLOOR_FRAGMENT)
    },
    meshes: {
        paper: createMesh(gl, paperGeometry(), MAX_BOXES),
        machine: createMesh(gl, slabGeometry({ half: [7.5, 7.5], radius: 1.9, height: -FLOOR_Y, bevel: 0.16 })),
        tray: createMesh(gl, slabGeometry({ half: [2.9, 3.4], radius: 0.4, height: 1.1, bevel: 0.08 })),
        floor: createMesh(gl, floorGeometry(260))
    },
    pictures: [createPicture(gl, printLabels()), createPicture(gl, printMat())] as const
});

type Kit = ReturnType<typeof createKit>;

const drawSolids = (kit: Kit, program: Program, frame: Frame) => {
    for (const machine of frame.machines.filter(({ show }) => show > 0)) {
        program.set('uOrigin', machine.origin);
        program.set('uGraphite', machine.graphite);
        program.set('uIsTray', 0);
        kit.meshes.machine.draw();
        if (machine.graphite > 0.5 && frame.drawer > 0) {
            program.set('uOrigin', [machine.origin[0], machine.origin[1] - 0.8, machine.origin[2] + TRAY_REST + frame.drawer * TRAY_REACH]);
            program.set('uIsTray', 1);
            kit.meshes.tray.draw();
        }
    }
};

/** Without a real GPU the printed scenes are the better page. */
const isSoftware = (gl: WebGL2RenderingContext): boolean => {
    const info = gl.getExtension('WEBGL_debug_renderer_info');
    return info !== null && /swiftshader|llvmpipe|softpipe|basic render/iu.test(String(gl.getParameter(info.UNMASKED_RENDERER_WEBGL)));
};

export const createStage = (canvas: HTMLCanvasElement): Stage => {
    const gl = canvas.getContext('webgl2', {
        alpha: false,
        antialias: true,
        powerPreference: 'high-performance'
    });
    if (gl === null || isSoftware(gl)) {
        throw new Error('No GPU for the live picture');
    }
    const kit = createKit(gl);
    const shadow = createShadow(gl);
    const { programs, meshes, pictures } = kit;
    gl.enable(gl.DEPTH_TEST);
    [shadow.texture, ...pictures].forEach((texture, unit) => {
        gl.activeTexture(gl.TEXTURE0 + unit);
        gl.bindTexture(gl.TEXTURE_2D, texture);
    });

    const drawShadow = (frame: Frame, sun: Float32Array, count: number) => {
        /* The shadow map must not be bound for reading while it is written. */
        gl.activeTexture(gl.TEXTURE0);
        gl.bindTexture(gl.TEXTURE_2D, null);
        gl.bindFramebuffer(gl.FRAMEBUFFER, shadow.target);
        gl.viewport(0, 0, SHADOW_SIZE, SHADOW_SIZE);
        gl.clear(gl.DEPTH_BUFFER_BIT);
        programs.solidShadow.use();
        programs.solidShadow.set('uView', sun);
        drawSolids(kit, programs.solidShadow, frame);
        programs.paperShadow.use();
        programs.paperShadow.set('uView', sun);
        meshes.paper.draw(count);
        gl.bindFramebuffer(gl.FRAMEBUFFER, null);
        gl.bindTexture(gl.TEXTURE_2D, shadow.texture);
    };

    return {
        resize: (width, height) => {
            canvas.width = width;
            canvas.height = height;
        },
        draw: frame => {
            const poses = frame.poses.filter(pose => pose.burn < 1 && pose.width > 0.03);
            const { instances, places, states } = pack(poses);
            const count = Math.min(poses.length, MAX_BOXES);
            const [, second] = frame.machines;
            const sun = sunFor([
                (second?.origin[0] ?? 0) * 0.5 * (second?.show ?? 0),
                0,
                (second?.origin[2] ?? 0) * 0.5 * (second?.show ?? 0)
            ]);
            meshes.paper.instance(instances);
            drawShadow(frame, sun, count);
            gl.viewport(0, 0, canvas.width, canvas.height);
            gl.clear(gl.DEPTH_BUFFER_BIT);
            const shared = { uShadow: 0, uPrint: 1, uMat: 2, uSun: sun, uBoxPlace: places, uBoxState: states };

            setRoom(programs.machine, frame, shared);
            drawSolids(kit, programs.machine, frame);
            setRoom(programs.paper, frame, shared);
            /* The canvas has no alpha; here it only softens the burning edge. */
            gl.enable(gl.SAMPLE_ALPHA_TO_COVERAGE);
            meshes.paper.draw(count);
            gl.disable(gl.SAMPLE_ALPHA_TO_COVERAGE);
            setRoom(programs.floor, frame, shared);
            programs.floor.set('uOrigin', [0, FLOOR_Y, 0]);
            programs.floor.set(
                'uSlabs',
                [0, 1].flatMap(index => {
                    const machine = frame.machines[index];
                    return machine === undefined ? [0, 0, 0, 0] : [machine.origin[0], 0, machine.origin[2], machine.show];
                })
            );
            meshes.floor.draw();
        },
        dispose: () => {
            Object.values(programs).forEach(program => {
                program.dispose();
            });
            gl.getExtension('WEBGL_lose_context')?.loseContext();
        }
    };
};
