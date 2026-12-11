import { findCodeRanges } from "@multica/ui/markdown/linkify";

const SPAN_RE = /^\$(?![\s$])((?:\\.|[^$\n\\])*?(?:[^\s$\\]|\\.))\$(?![\w$])/;
const CJK_RE = /[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}]/u;

/**
 * The `$…$` expression at the start of `src`, or null. `before` is the
 * character preceding it.
 *
 * Money and shell variables must stay text (`$100~$120`, `$HOME and $PATH`),
 * so a closing `$` may not follow a space or precede a word character, and
 * the expression must look like math.
 */
export function matchInlineMath(src: string, before = ""): { raw: string; expression: string } | null {
  if (/[\w$\\]/.test(before)) return null;
  const match = SPAN_RE.exec(src);
  if (!match) return null;
  const expression = match[1]!;
  if (!/[A-Za-z\\^_=+]/.test(expression) || CJK_RE.test(expression)) return null;
  // `$5k (about A$)` is two prices, not an expression.
  if (/^\d/.test(expression) && /\s/.test(expression) && !/[=^_\\+*/<>]/.test(expression)) return null;
  return { raw: match[0], expression };
}

/** Rewrites `$…$` as `$$…$$`, the inline form remark-math reads, for the
 *  readonly renderer. */
export function inlineMathToRemark(markdown: string): string {
  if (!/\$[^$\n]+\$/.test(markdown)) return markdown;
  // findCodeRanges also reports `$…$` itself; those are the spans wanted here.
  const code = findCodeRanges(markdown).filter((range) => !/^\$(?!\$)/.test(markdown.slice(range.start, range.end)));
  let out = "";
  let i = 0;
  while (i < markdown.length) {
    const at = markdown.indexOf("$", i);
    if (at === -1) break;
    out += markdown.slice(i, at);
    const range = code.find((r) => at >= r.start && at < r.end);
    const match = range ? null : matchInlineMath(markdown.slice(at), markdown[at - 1]);
    const raw = range ? markdown.slice(at, range.end) : (match?.raw ?? "$");
    out += match ? "$$" + match.expression + "$$" : raw;
    i = at + raw.length;
  }
  return out + markdown.slice(i);
}
