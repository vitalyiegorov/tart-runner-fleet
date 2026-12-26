type Value = number | readonly number[] | Float32Array;

export interface Program {
    readonly use: () => void;
    readonly set: (name: string, value: Value) => void;
    readonly dispose: () => void;
}

const compile = (gl: WebGL2RenderingContext, type: number, source: string): WebGLShader => {
    const shader = gl.createShader(type);
    if (shader === null) {
        throw new Error('WebGL cannot create a shader');
    }
    gl.shaderSource(shader, `#version 300 es\n${source}`);
    gl.compileShader(shader);
    return shader;
};

type Uniform = readonly [WebGLActiveInfo, WebGLUniformLocation];

const upload = (gl: WebGL2RenderingContext, [info, at]: Uniform, value: Value) => {
    if (typeof value === 'number') {
        if (info.type === gl.FLOAT) {
            gl.uniform1f(at, value);
        } else {
            gl.uniform1i(at, value);
        }
        return;
    }
    const data = value instanceof Float32Array ? value : new Float32Array(value);
    if (info.type === gl.FLOAT_MAT4) {
        gl.uniformMatrix4fv(at, false, data);
    } else if (info.type === gl.FLOAT_VEC4) {
        gl.uniform4fv(at, data);
    } else if (info.type === gl.FLOAT_VEC3) {
        gl.uniform3fv(at, data);
    } else {
        gl.uniform2fv(at, data);
    }
};

/** Compiles and links one program and remembers its uniforms by name. Unknown names are ignored. */
export const createProgram = (gl: WebGL2RenderingContext, vertex: string, fragment: string): Program => {
    const program = gl.createProgram();
    gl.attachShader(program, compile(gl, gl.VERTEX_SHADER, vertex));
    gl.attachShader(program, compile(gl, gl.FRAGMENT_SHADER, fragment));
    gl.linkProgram(program);
    if (gl.getProgramParameter(program, gl.LINK_STATUS) !== true) {
        const log = (gl.getAttachedShaders(program) ?? []).map(shader => gl.getShaderInfoLog(shader)).join('\n');
        throw new Error(`Shader did not link: ${gl.getProgramInfoLog(program) ?? ''}\n${log}`);
    }
    const uniforms = new Map<string, Uniform>();
    const count = Number(gl.getProgramParameter(program, gl.ACTIVE_UNIFORMS));
    for (let index = 0; index < count; index += 1) {
        const info = gl.getActiveUniform(program, index);
        const at = info === null ? null : gl.getUniformLocation(program, info.name);
        if (info !== null && at !== null) {
            uniforms.set(info.name.replace('[0]', ''), [info, at]);
        }
    }
    return {
        use: () => {
            gl.useProgram(program);
        },
        set: (name, value) => {
            const found = uniforms.get(name);
            if (found !== undefined) {
                upload(gl, found, value);
            }
        },
        dispose: () => {
            gl.deleteProgram(program);
        }
    };
};
