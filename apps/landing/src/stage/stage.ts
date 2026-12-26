import { lookAt, multiply, normalize, orthographic } from './gl/matrix';
import { MAX_BOXES } from './gl/shader-light';
import { SHADOW_SIZE, createShadow } from './gl/texture';
import { FLOOR_Y, createKit, drawMarks, drawSolids } from './kit';
import { pack } from './pack';
import { createSharpness } from './sharpness';

import type { Frame } from './frame';
import type { Vec3 } from './gl/matrix';
import type { Program } from './gl/program';
import type { Kit } from './kit';

export interface Stage {
    readonly draw: (frame: Frame) => void;
    readonly dispose: () => void;
}

const MAX_RATIO = 2;
/** A plain monitor gets a finer picture than it has pixels, as long as the machine keeps up. */
const FINE_RATIO = 1.5;
const MIN_RATIO = 1;

const KEY: Vec3 = normalize([-0.62, 1, 0.28]);

const sunFor = (center: Vec3): Float32Array =>
    multiply(orthographic(19, 1, 70), lookAt([center[0] + KEY[0] * 34, center[1] + KEY[1] * 34, center[2] + KEY[2] * 34], center));

/** Linear light to the value the screen takes, as `encode` does in the shaders. */
const encode = (light: number): number => (light < 0.0031308 ? light * 12.92 : 1.055 * light ** (1 / 2.4) - 0.055);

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

const drawFloor = ({ programs, meshes }: Kit, { machines }: Frame) => {
    programs.floor.set('uOrigin', [0, FLOOR_Y, 0]);
    programs.floor.set(
        'uSlabs',
        [0, 1].flatMap(index => {
            const machine = machines[index];
            return machine === undefined ? [0, 0, 0, 0] : [machine.origin[0], 0, machine.origin[2], machine.show];
        })
    );
    meshes.floor.draw();
};

/** Without a real GPU the printed scenes are the better page. */
const isSoftware = (gl: WebGL2RenderingContext): boolean => {
    const info = gl.getExtension('WEBGL_debug_renderer_info');
    return info !== null && /swiftshader|llvmpipe|softpipe|basic render/iu.test(String(gl.getParameter(info.UNMASKED_RENDERER_WEBGL)));
};

export const createStage = (canvas: HTMLCanvasElement): Stage => {
    const gl = canvas.getContext('webgl2', {
        alpha: false,
        antialias: true
    });
    if (gl === null || isSoftware(gl)) {
        throw new Error('No GPU for the live picture');
    }
    const kit = createKit(gl);
    const shadow = createShadow(gl);
    const { programs, meshes, pictures, labels } = kit;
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
        /* Printing a new label on the way here may have switched units. */
        gl.activeTexture(gl.TEXTURE0);
        gl.bindTexture(gl.TEXTURE_2D, shadow.texture);
    };

    return {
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
            /* The table has an end. Past it the picture is still the colour of the page. */
            gl.clearColor(encode(frame.ground[0]), encode(frame.ground[1]), encode(frame.ground[2]), 1);
            gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
            const shared = { uTall: canvas.clientHeight, uShadow: 0, uPrint: 1, uMat: 2, uSun: sun, uBoxPlace: places, uBoxState: states };

            setRoom(programs.machine, frame, shared);
            drawSolids(kit, programs.machine, frame);
            setRoom(programs.paper, frame, shared);
            /* The canvas has no alpha; here it only softens the burning edge. */
            if (poses.some(pose => pose.burn > 0)) {
                gl.enable(gl.SAMPLE_ALPHA_TO_COVERAGE);
            }
            meshes.paper.draw(count);
            gl.disable(gl.SAMPLE_ALPHA_TO_COVERAGE);
            setRoom(programs.floor, frame, shared);
            drawFloor(kit, frame);
            drawMarks(gl, kit, frame);
        },
        dispose: () => {
            gl.getExtension('WEBGL_lose_context')?.loseContext();
        }
    };
};

/** Fits the picture to its canvas, and makes it coarser while the machine cannot keep up. */
export const createSize = (canvas: HTMLCanvasElement) => {
    let ratio = Math.min(Math.max(window.devicePixelRatio, FINE_RATIO), MAX_RATIO);
    const sharpness = createSharpness(ratio, MIN_RATIO);
    const fit = () => {
        canvas.width = Math.round(canvas.clientWidth * ratio);
        canvas.height = Math.round(canvas.clientHeight * ratio);
    };
    const pace = (delta: number) => {
        /* A page that was out of sight comes back with one long gap. That says nothing about the machine. */
        const next = delta < 0.25 ? sharpness(delta) : ratio;
        if (next !== ratio) {
            ratio = next;
            fit();
        }
    };
    return { fit, pace };
};
