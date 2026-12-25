"""Rewrite the int8 model so it gives the same answers on every CPU.

Processors without VNNI add pairs of 8-bit products in 16 bits, which overflows
when weights use the full int8 range: on such machines the published model
missed plain names and mislabelled OTPs. Halving each weight and doubling its
scale leaves the maths unchanged, to within rounding, and makes overflow
impossible (255 * 64 * 2 < 32768).
"""
import sys

import numpy as np
import onnx
from onnx import numpy_helper


def narrow(source, target):
    model = onnx.load(source)
    init = {i.name: i for i in model.graph.initializer}
    pairs = []
    for node in model.graph.node:
        if node.op_type == "MatMulInteger":
            weight, zero = node.input[1], node.input[3]
            scale = weight.removesuffix("_quantized") + "_scale"
        elif node.op_type == "QAttention":
            weight, scale, zero = node.input[1], node.input[4], node.input[7]
        else:
            continue
        if weight not in init:
            continue  # both sides are activations
        if numpy_helper.to_array(init[zero]).any():
            raise SystemExit(f"{weight}: expected symmetric weights")
        pairs.append((weight, scale))
    if not pairs or len({w for w, _ in pairs}) != len(pairs) or len({s for _, s in pairs}) != len(pairs):
        raise SystemExit("unexpected model layout")
    for weight, scale in pairs:
        w = np.rint(numpy_helper.to_array(init[weight]).astype(np.float32) / 2).astype(np.int8)
        s = numpy_helper.to_array(init[scale]) * 2
        init[weight].CopyFrom(numpy_helper.from_array(w, weight))
        init[scale].CopyFrom(numpy_helper.from_array(s, scale))
    onnx.save(model, target)
    print(f"narrowed {len(pairs)} weight matrices")


if __name__ == "__main__":
    narrow(*sys.argv[1:])
