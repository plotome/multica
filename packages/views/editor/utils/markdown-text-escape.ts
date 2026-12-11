/**
 * Escapes a text node for Markdown, as little as keeps its meaning.
 *
 * @tiptap/markdown backslash-escapes every `_ [ ]` and entity-encodes every
 * `& < >`. That rewrites prose (`claim\_id`, `A -&gt; B`) and breaks syntax
 * the schema holds as plain text: wiki links, footnote references, custom
 * callout markers and inline comments.
 */
const BRACKETS_RE =
  /<!--[\s\S]*?-->|^\[![\w-]+\][+-]?|!?\[\[[^[\]\n]+\]\](?![([:])|\[(?![ xX]\]|[@/])[^[\]\n\\]+\](?![([:])/g;

function escapePlain(text: string): string {
  return text
    .replace(/&(?=#?\w+;)/g, "&amp;")
    .replace(/<(?=[A-Za-z/!?])/g, "&lt;")
    .replace(/^(\s*)>/gm, "$1&gt;")
    .replace(/[\\`*[\]~]/g, "\\$&")
    .replace(/_/g, (char, at: number, all: string) =>
      // Between letters or digits `_` never opens or closes emphasis.
      /[\p{L}\p{N}]/u.test(all[at - 1] ?? "") && /[\p{L}\p{N}]/u.test(all[at + 1] ?? "") ? char : `\\${char}`,
    );
}

export function escapeMarkdownText(text: string, insideLink = false): string {
  if (insideLink) return escapePlain(text);
  let out = "";
  let from = 0;
  for (const match of text.matchAll(BRACKETS_RE)) {
    out += escapePlain(text.slice(from, match.index));
    const span = match[0];
    // A single-bracket label keeps its brackets but not raw emphasis inside.
    out += /^\[[^[!^]/.test(span) ? `[${escapePlain(span.slice(1, -1))}]` : span;
    from = match.index + span.length;
  }
  return out + escapePlain(text.slice(from));
}

interface TextEncoder {
  encodeTextForMarkdown(text: string, node: MarkdownNode, parent?: MarkdownNode): string;
  codeTypes: Set<string>;
}
interface MarkdownNode {
  type?: string;
  marks?: (string | { type: string })[];
}

/** Replaces the text escaping of one MarkdownManager. The methods are private
 *  to @tiptap/markdown; markdown-fidelity.test.ts fails if they move. */
export function installMarkdownTextEscaping(manager: object): void {
  const target = manager as TextEncoder;
  target.encodeTextForMarkdown = (text, node, parent) => {
    const marks = (node.marks ?? []).map((mark) => (typeof mark === "string" ? mark : mark.type));
    if ((parent?.type && target.codeTypes.has(parent.type)) || marks.some((mark) => target.codeTypes.has(mark))) {
      return text;
    }
    return escapeMarkdownText(text, marks.includes("link"));
  };
}
