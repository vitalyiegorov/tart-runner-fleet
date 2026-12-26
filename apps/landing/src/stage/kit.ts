import { TRAY_REACH, TRAY_REST } from './frame';
import { floorGeometry, paperGeometry, slabGeometry } from './gl/geometry';
import { createMesh } from './gl/mesh';
import { createProgram } from './gl/program';
import { MAX_BOXES } from './gl/shader-light';
import { MARK_FRAGMENT, MARK_VERTEX } from './gl/shader-mark';
import { PAPER_FRAGMENT, PAPER_SHADOW, PAPER_VERTEX } from './gl/shader-paper';
import { FLOOR_FRAGMENT, MACHINE_FRAGMENT, SOLID_SHADOW, SOLID_VERTEX } from './gl/shader-room';
import { createLabelTexture, createLabels } from './labels';
import { createMatTexture } from './prints';

import type { Frame } from './frame';
import type { Program } from './gl/program';

export const FLOOR_Y = -2.7;

/** Everything the picture is drawn with, made once. */
export const createKit = (gl: WebGL2RenderingContext) => {
    const pictures = [createLabelTexture(gl), createMatTexture(gl)] as const;
    return {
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
        pictures,
        labels: createLabels(gl, pictures[0])
    };
};

export type Kit = ReturnType<typeof createKit>;

/** The marks lie on each other in one plane, so none of them may write its depth and hide the next. */
export const drawMarks = (gl: WebGL2RenderingContext, kit: Kit, frame: Frame) => {
    gl.enable(gl.BLEND);
    gl.blendFunc(gl.SRC_ALPHA, gl.ONE_MINUS_SRC_ALPHA);
    gl.depthMask(false);
    const { mark } = kit.programs;
    mark.use();
    mark.set('uView', frame.view.matrix);
    mark.set('uPrint', 1);
    for (const { x, z, width, depth, tone, letter, edge, sheet, ink, free } of frame.marks) {
        mark.set('uPlace', [x, z, width, depth]);
        mark.set('uTone', tone);
        mark.set('uLetter', letter);
        mark.set('uInk', ink);
        mark.set('uFree', free);
        mark.set('uCode', sheet === null ? -1 : kit.labels.codeOf(sheet));
        mark.set('uEdge', ['filled', 'dashed', 'bare'].indexOf(edge));
        kit.meshes.mark.draw();
    }
    gl.depthMask(true);
    gl.disable(gl.BLEND);
};

export const drawSolids = (kit: Kit, program: Program, frame: Frame) => {
    for (const machine of frame.machines.filter(({ show }) => show > 0)) {
        program.set('uOrigin', machine.origin);
        program.set('uGraphite', machine.graphite);
        program.set('uIsTray', 0);
        program.set('uName', kit.labels.codeOf(machine.name));
        kit.meshes.machine.draw();
        if (machine.graphite > 0.5 && frame.drawer > 0) {
            program.set('uOrigin', [machine.origin[0], machine.origin[1] - 0.8, machine.origin[2] + TRAY_REST + frame.drawer * TRAY_REACH]);
            program.set('uIsTray', 1);
            kit.meshes.tray.draw();
        }
    }
};
