// @vitest-environment node
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

/**
 * A backdrop filter holds a compositor layer even at opacity 0. Inside a card
 * clipped with `corner-shape`, Chromium adds a mask as large as the card for
 * each one, so a comment with nine images ran out of tile memory and was
 * painted with missing pieces. Toolbars that rest hidden must not blur.
 */
const css = (file: string) => readFileSync(join(__dirname, file), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");

function hiddenRules(source: string) {
  return [...source.matchAll(/([^{}]+)\{([^{}]*)\}/g)]
    .map(([, selector, body]) => ({ selector: selector!.trim(), body: body! }))
    .filter(({ selector, body }) => /toolbar$/.test(selector) && /(^|[\s;])opacity:\s*0\s*;/.test(body));
}

describe("toolbars that rest hidden", () => {
  it("does not blur behind an image toolbar until it is shown", () => {
    const rules = hiddenRules(css("attachment.css"));
    expect(rules).toHaveLength(1);
    expect(rules[0]!.body).not.toMatch(/backdrop-filter/);
  });

  it("turns the blur off while a diagram toolbar is hidden", () => {
    const rules = hiddenRules(css("mermaid.css"));
    expect(rules).toHaveLength(1);
    expect(rules[0]!.body).toMatch(/backdrop-filter:\s*none/);
  });
});
