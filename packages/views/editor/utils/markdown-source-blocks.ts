/**
 * Markdown the document schema has no node for, kept as source.
 *
 * The parser drops or rewrites frontmatter, HTML comments, footnotes and link
 * definitions, so opening and saving a document used to lose them. On load
 * each becomes a fenced block in one of SOURCE_BLOCK_LANGUAGES, an ordinary
 * code block holding the exact source; CodeBlockExtension writes such a block
 * back without its fence.
 *
 * A code block rather than new node types because collaborators may run an
 * older client: an editor deletes node types it does not know from the shared
 * document, but every client can hold a code block.
 */
import { findBlockCodeRanges, findCodeRanges, isInsideCode } from "@multica/ui/markdown/linkify";

export const SOURCE_BLOCK_LANGUAGES = [
  "@frontmatter",
  "@comment",
  "@footnote",
  "@reference",
] as const;

export type SourceBlockLanguage = (typeof SOURCE_BLOCK_LANGUAGES)[number];

export function isSourceBlockLanguage(language: unknown): language is SourceBlockLanguage {
  return (SOURCE_BLOCK_LANGUAGES as readonly unknown[]).includes(language);
}

const MAYBE_SOURCE_RE = /^---[ \t]*\n|<!--|^ {0,3}\[[^\n]+\]:/m;
const FOOTNOTE_RE = /^\[\^[^\]\s]+\]:/;
const REFERENCE_RE =
  /^ {0,3}\[(?!\^)(?:[^[\]\\]|\\.)+\]:[ \t]*(?:<[^<>]*>|[^\s<]\S*)(?:[ \t]+(?:"[^"]*"|'[^']*'|\([^()]*\)))?[ \t]*$/;

/** Whether `markdown` defines link references, which resolve document-wide. */
export function hasReferenceDefinitions(markdown: string): boolean {
  return markdown.split("\n").some((line) => REFERENCE_RE.test(line));
}

function fenced(language: SourceBlockLanguage, lines: string[]): string[] {
  const source = lines.join("\n");
  let length = 3;
  for (const [run] of source.matchAll(/`+/g)) length = Math.max(length, run.length + 1);
  const fence = "`".repeat(length);
  return [`${fence}${language}`, ...lines, fence];
}

/** The line after a leading YAML block, or 0. */
function frontmatterEnd(lines: string[]): number {
  if (lines[0]?.trimEnd() !== "---") return 0;
  if (!/^[^\s#:][^:]*:(?:\s|$)/.test(lines[1] ?? "")) return 0;
  for (let i = 2; i < lines.length; i++) {
    if (lines[i]!.trimEnd() === "---") return i + 1;
    if (lines[i]!.trim() === "") return 0;
  }
  return 0;
}

/** The line after the comments starting at `start`, or `start` when other
 *  content shares their lines. */
function commentEnd(lines: string[], start: number): number {
  let text = "";
  for (let i = start; i < lines.length; i++) {
    text += `${lines[i]}\n`;
    if (!lines[i]!.includes("-->")) continue;
    return text.replace(/<!--[\s\S]*?-->/g, "").trim() === "" ? i + 1 : start;
  }
  return start;
}

/** The line after the footnote starting at `start`: its paragraph, then any
 *  indented blocks that continue it. */
function footnoteEnd(lines: string[], start: number): number {
  let end = start + 1;
  while (end < lines.length) {
    if (lines[end]!.trim() !== "") {
      if (FOOTNOTE_RE.test(lines[end]!)) break;
      end++;
      continue;
    }
    let next = end;
    while (next < lines.length && lines[next]!.trim() === "") next++;
    if (next >= lines.length || !/^(?: {4}|\t)/.test(lines[next]!)) break;
    end = next;
  }
  return end;
}

/** Inline comments become literal text, so they survive as typed characters. */
function escapeInlineComments(markdown: string): string {
  if (!markdown.includes("<!--")) return markdown;
  const code = findCodeRanges(markdown);
  return markdown.replace(/<!--[\s\S]*?-->/g, (comment, at: number) =>
    isInsideCode(at, code) || /\n[ \t]*\n/.test(comment) ? comment : `&lt;${comment.slice(1)}`,
  );
}

/** Puts the constructs above into source blocks. Editing paths only: the
 *  readonly renderer parses the stored Markdown itself. */
export function preserveMarkdownSource(markdown: string): string {
  if (!MAYBE_SOURCE_RE.test(markdown)) return markdown;
  const lines = markdown.split("\n");
  const codeRanges = findBlockCodeRanges(markdown);
  const offsets: number[] = [];
  let offset = 0;
  for (const line of lines) {
    offsets.push(offset);
    offset += line.length + 1;
  }

  const out: string[] = [];
  let pending: { language: SourceBlockLanguage; lines: string[]; blanks: number } | null = null;
  const flush = () => {
    if (!pending) return;
    if (out.length && out.at(-1) !== "") out.push("");
    out.push(...fenced(pending.language, pending.lines));
    // The definitions stay in place too: the parser resolves references from
    // them and leaves no node behind.
    if (pending.language === "@reference") out.push(...pending.lines);
    out.push(...Array<string>(Math.max(pending.blanks, 1)).fill(""));
    pending = null;
  };
  const add = (language: SourceBlockLanguage, from: number, to: number) => {
    if (pending && pending.language !== language) flush();
    pending = pending
      ? { language, lines: [...pending.lines, ...Array<string>(pending.blanks).fill(""), ...lines.slice(from, to)], blanks: 0 }
      : { language, lines: lines.slice(from, to), blanks: 0 };
  };

  let i = frontmatterEnd(lines);
  if (i > 0) add("@frontmatter", 0, i);
  while (i < lines.length) {
    const line = lines[i]!;
    const inCode = isInsideCode(offsets[i]!, codeRanges);
    if (!inCode && line.trim() === "" && pending) {
      (pending as { blanks: number }).blanks++;
      i++;
      continue;
    }
    if (!inCode) {
      const afterBlank = i === 0 || lines[i - 1]!.trim() === "" || pending !== null;
      let language: SourceBlockLanguage | null = null;
      let end = i;
      if (line.startsWith("<!--")) {
        language = "@comment";
        end = commentEnd(lines, i);
      } else if (FOOTNOTE_RE.test(line)) {
        language = "@footnote";
        end = footnoteEnd(lines, i);
      } else if (afterBlank && REFERENCE_RE.test(line)) {
        language = "@reference";
        end = i + 1;
      }
      if (language && end > i) {
        add(language, i, end);
        i = end;
        continue;
      }
    }
    flush();
    out.push(line);
    i++;
  }
  flush();
  // Leading blank lines would load as an empty paragraph.
  return escapeInlineComments(out.join("\n").replace(/^\n+(?=`{3,}@)/, ""));
}
