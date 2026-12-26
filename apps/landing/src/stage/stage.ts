import { floorGeometry, paperGeometry, slabGeometry } from './gl/geometry';
import { lookAt, multiply, normalize, orthographic } from './gl/matrix';
import { createMesh } from './gl/mesh';
import { createProgram } from './gl/program';
import { MAX_BOXES } from './gl/shader-light';
import { MARK_FRAGMENT, MARK_VERTEX } from './gl/shader-mark';
import { PAPER_FRAGMENT, PAPER_SHADOW, PAPER_VERTEX } from './gl/shader-paper';
import { FLOOR_FRAGMENT, MACHINE_FRAGMENT, SOLID_SHADOW, SOLID_VERTEX } from './gl/shader-room';
import { createLabelTexture, createLabels } from './labels';
import { printMat } from './prints';
import { SHAPE_LIST } from './shapes';

import type { View } from './camera';
import type { Vec3 } from './gl/matrix';
import type { Program } from './gl/program';
import type { Pose } from './job';
import type { Labels } from './labels';
import type { Sheet } from './shapes';

export interface Machine {
    readonly origin: Vec3;
    readonly graphite: number;
    readonly show: number;
    /** What its owner calls it, cut into the side. */
    readonly name: Sheet;
}

/** A footprint drawn on the mat, its near left corner at `x`, `z`. */
export interface Mark {
    readonly x: number;
    readonly z: number;
    readonly width: number;
    readonly depth: number;
    readonly tone: readonly [number, number, number, number];
    readonly sheet: Sheet | null;
}

export interface Frame {
    readonly view: View;
    readonly poses: readonly Pose[];
    readonly machines: readonly Machine[];
    readonly marks: readonly Mark[];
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
export const TRAY_REACH = 6.5;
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

/** Sharp at a slant, smooth from afar. The texture must be bound. */
const tune = (gl: WebGL2RenderingContext, texture: WebGLTexture): WebGLTexture => {
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR_MIPMAP_LINEAR);
    const sharper = gl.getExtension('EXT_texture_filter_anisotropic');
    if (sharper !== null) {
        gl.texParameterf(gl.TEXTURE_2D, sharper.TEXTURE_MAX_ANISOTROPY_EXT, 8);
    }
    return texture;
};

const createPicture = (gl: WebGL2RenderingContext, source: HTMLCanvasElement): WebGLTexture => {
    const texture = gl.createTexture();
    gl.bindTexture(gl.TEXTURE_2D, texture);
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, source);
    gl.generateMipmap(gl.TEXTURE_2D);
    return tune(gl, texture);
};

/** Packs the poses twice: per instance for the vertex shader, and as boxes for light and shade. */
const pack = (poses: readonly Pose[], labels: Labels) => {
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
                labels.codeOf(pose.sheet),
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
        floor: createProgram(gl, SOLID_VERTEX, FLOOR_FRAGMENT),
        mark: createProgram(gl, MARK_VERTEX, MARK_FRAGMENT)
    },
    meshes: {
        paper: createMesh(gl, paperGeometry(), MAX_BOXES),
        machine: createMesh(gl, slabGeometry({ half: [7.5, 7.5], radius: 1.9, height: -FLOOR_Y, bevel: 0.16 })),
        tray: createMesh(gl, slabGeometry({ half: [4.4, 3], radius: 0.4, height: 1.1, bevel: 0.08 })),
        floor: createMesh(gl, floorGeometry(260)),
        mark: createMesh(gl, floorGeometry(1))
    },
    pictures: [tune(gl, createLabelTexture(gl)), createPicture(gl, printMat())] as const
});

type Kit = ReturnType<typeof createKit>;

const drawMarks = (kit: Kit, frame: Frame, labels: Labels) => {
    const { mark } = kit.programs;
    mark.use();
    mark.set('uView', frame.view.matrix);
    mark.set('uPrint', 1);
    for (const { x, z, width, depth, tone, sheet } of frame.marks) {
        mark.set('uPlace', [x, z, width, depth]);
        mark.set('uTone', tone);
        mark.set('uCode', sheet === null ? -1 : labels.codeOf(sheet));
        mark.set('uDash', sheet === null ? 0 : 1);
        kit.meshes.mark.draw();
    }
};

const drawSolids = (kit: Kit, program: Program, frame: Frame, labels: Labels) => {
    for (const machine of frame.machines.filter(({ show }) => show > 0)) {
        program.set('uOrigin', machine.origin);
        program.set('uGraphite', machine.graphite);
        program.set('uIsTray', 0);
        program.set('uName', labels.codeOf(machine.name));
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
    const labels = createLabels(gl, pictures[0]);
    SHAPE_LIST.forEach(labels.codeOf);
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
        drawSolids(kit, programs.solidShadow, frame, labels);
        programs.paperShadow.use();
        programs.paperShadow.set('uView', sun);
        meshes.paper.draw(count);
        gl.bindFramebuffer(gl.FRAMEBUFFER, null);
        /* Printing a new label on the way here may have switched units. */
        gl.activeTexture(gl.TEXTURE0);
        gl.bindTexture(gl.TEXTURE_2D, shadow.texture);
    };

    return {
        resize: (width, height) => {
            canvas.width = width;
            canvas.height = height;
        },
        draw: frame => {
            const poses = frame.poses.filter(pose => pose.burn < 1 && pose.width > 0.03);
            const { instances, places, states } = pack(poses, labels);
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
            drawSolids(kit, programs.machine, frame, labels);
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
            gl.enable(gl.BLEND);
            gl.blendFunc(gl.SRC_ALPHA, gl.ONE_MINUS_SRC_ALPHA);
            drawMarks(kit, frame, labels);
            gl.disable(gl.BLEND);
        },
        dispose: () => {
            Object.values(programs).forEach(program => {
                program.dispose();
            });
            gl.getExtension('WEBGL_lose_context')?.loseContext();
        }
    };
};
