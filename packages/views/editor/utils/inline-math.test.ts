// @vitest-environment node
import { describe, expect, it } from "vitest";
import { inlineMathToRemark } from "./inline-math";

describe("inlineMathToRemark", () => {
  it.each([
    ["Let $E=mc^2$.", "Let $$E=mc^2$$."],
    ["$a_1$ and $\\frac{1}{2}$", "$$a_1$$ and $$\\frac{1}{2}$$"],
    ["$100~$120", "$100~$120"],
    ["`$x$` then $x$", "`$x$` then $$x$$"],
    ["$$\nx\n$$", "$$\nx\n$$"],
    ["US$x$ stays", "US$x$ stays"],
  ])("%s", (markdown, expected) => {
    expect(inlineMathToRemark(markdown)).toBe(expected);
  });
});
