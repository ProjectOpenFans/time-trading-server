import assert from "node:assert/strict";
import test from "node:test";
import {numberInputConstraints} from "./web/contracts.js";
import {parseJSON} from "./web/ui.js";

test("integer steps start at the first allowed integer", () => {
  for (const [minimum, expected] of [[0.5, "1"], [0.01, "1"], [-1.8, "-1"], [0, "0"], [7, "7"]]) {
    const constraints = numberInputConstraints({type: "integer", minimum, maximum: 9.5});
    assert.deepEqual(constraints, {min: expected, max: "9.5", step: 1});
  }
  assert.equal(numberInputConstraints({type: "integer"}).min, undefined);
});

test("integer bounds preserve JSON precision", {skip: typeof JSON.rawJSON !== "function"}, () => {
  for (const [raw, expected] of [["1.00000000000000000001", "2"], ["9007199254740992.1", "9007199254740993"]]) {
    const minimum = parseJSON(raw, "minimum");
    assert.equal(numberInputConstraints({type: "integer", minimum}).min, expected);
  }
});

test("decimal inputs keep their fractional bounds", () => {
  const constraints = numberInputConstraints({type: "number", minimum: 0.5, maximum: 1.5});
  assert.deepEqual(constraints, {min: "0.5", max: "1.5", step: "any"});
});
