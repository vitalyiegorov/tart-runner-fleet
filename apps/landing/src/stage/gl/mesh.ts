/** Positions, normals and one free vec4 per vertex: 10 floats. */
export interface Geometry {
    readonly vertices: Float32Array;
    readonly indices: Uint16Array;
}

export interface Mesh {
    readonly draw: (instances?: number) => void;
    readonly instance: (data: Float32Array) => void;
}

const FLOATS = 10;
const INSTANCE_FLOATS = 12;
const LAYOUT = [
    [0, 3, 0],
    [1, 3, 12],
    [2, 4, 24]
] as const;

export const createMesh = (gl: WebGL2RenderingContext, geometry: Geometry, maxInstances = 0): Mesh => {
    const array = gl.createVertexArray();
    gl.bindVertexArray(array);
    gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
    gl.bufferData(gl.ARRAY_BUFFER, geometry.vertices, gl.STATIC_DRAW);
    for (const [slot, size, offset] of LAYOUT) {
        gl.enableVertexAttribArray(slot);
        gl.vertexAttribPointer(slot, size, gl.FLOAT, false, FLOATS * 4, offset);
    }
    gl.bindBuffer(gl.ELEMENT_ARRAY_BUFFER, gl.createBuffer());
    gl.bufferData(gl.ELEMENT_ARRAY_BUFFER, geometry.indices, gl.STATIC_DRAW);

    const buffer = maxInstances > 0 ? gl.createBuffer() : null;
    if (buffer !== null) {
        gl.bindBuffer(gl.ARRAY_BUFFER, buffer);
        gl.bufferData(gl.ARRAY_BUFFER, maxInstances * INSTANCE_FLOATS * 4, gl.DYNAMIC_DRAW);
        for (let slot = 0; slot < 3; slot += 1) {
            gl.enableVertexAttribArray(3 + slot);
            gl.vertexAttribPointer(3 + slot, 4, gl.FLOAT, false, INSTANCE_FLOATS * 4, slot * 16);
            gl.vertexAttribDivisor(3 + slot, 1);
        }
    }
    gl.bindVertexArray(null);

    return {
        draw: (instances = 1) => {
            gl.bindVertexArray(array);
            gl.drawElementsInstanced(gl.TRIANGLES, geometry.indices.length, gl.UNSIGNED_SHORT, 0, instances);
        },
        instance: data => {
            gl.bindBuffer(gl.ARRAY_BUFFER, buffer);
            gl.bufferSubData(gl.ARRAY_BUFFER, 0, data);
        }
    };
};
