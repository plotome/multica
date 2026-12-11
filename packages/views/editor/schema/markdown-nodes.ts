/**
 * Stock nodes whose Markdown form loses content, with codecs that keep it.
 */
import { Extension, type JSONContent, type MarkdownParseHelpers } from "@tiptap/core";
import { Paragraph } from "@tiptap/extension-paragraph";
import { Table } from "@tiptap/extension-table";
import { Markdown } from "@tiptap/markdown";
import { installMarkdownTextEscaping } from "../utils/markdown-text-escape";

const CJK_CHAR = "\\p{Script=Han}\\p{Script=Hiragana}\\p{Script=Katakana}\\p{Script=Hangul}\\u3000-\\u303f\\uff00-\\uffef‘’“”";
const CJK_RE = new RegExp(`[${CJK_CHAR}]`, "u");

/**
 * Inline content as blocks: images are blocks in this schema, so one inside a
 * line of text splits the line around it. Left inline, the schema check drops
 * the whole paragraph or table cell.
 */
function splitAtImages(content: JSONContent[]): JSONContent[] {
  if (!content.some((node) => node.type === "image")) return [{ type: "paragraph", content }];
  const blocks: JSONContent[] = [];
  let line: JSONContent[] = [];
  const endLine = () => {
    while (line.length && isGap(line[0]!)) line.shift();
    while (line.length && isGap(line.at(-1)!)) line.pop();
    if (line.length) {
      trimText(line[0]!, "trimStart");
      trimText(line.at(-1)!, "trimEnd");
      blocks.push({ type: "paragraph", content: line });
    }
    line = [];
  };
  for (const node of content) {
    if (node.type === "image") {
      endLine();
      blocks.push(node);
    } else {
      line.push(node);
    }
  }
  endLine();
  return blocks;
}

const trimText = (node: JSONContent, side: "trimStart" | "trimEnd") => {
  if (node.type === "text") node.text = node.text![side]();
};
const isGap = (node: JSONContent) =>
  node.type === "hardBreak" || (node.type === "text" && !node.text?.trim());

export const MarkdownParagraph = Paragraph.extend({
  parseMarkdown(token, helpers) {
    const parsed = Paragraph.config.parseMarkdown!.call(this as never, token, helpers) as JSONContent;
    if (Array.isArray(parsed) || parsed.type !== "paragraph" || !parsed.content?.length) return parsed;
    const blocks = splitAtImages(parsed.content);
    return (blocks.length === 1 ? blocks[0]! : blocks) as JSONContent;
  },
});

interface TableCellToken {
  tokens: Parameters<MarkdownParseHelpers["parseInline"]>[0];
  align?: string | null;
}

/** A cell's Markdown: one line, its `|` escaped, code spans included. */
function cellText(cell: JSONContent, renderChildren: (nodes: JSONContent | JSONContent[]) => string): string {
  const blocks = cell.content ?? [];
  const rendered = blocks.length > 1 ? blocks.map((block) => renderChildren(block)) : [renderChildren(blocks)];
  return rendered
    .join("\n")
    .replace(/[ \t]*\r?\n[ \t]*/g, "<br>")
    .replace(/\s+/g, " ")
    .trim()
    .replace(/(\\*)\|/g, (_match, slashes: string) => (slashes.length % 2 ? `${slashes}|` : `${slashes}\\|`));
}

const DELIMITERS: Record<string, string> = { left: ":---", center: ":---:", right: "---:" };

export const MarkdownTable = Table.extend({
  parseMarkdown(token, helpers) {
    const table = token as unknown as { header?: TableCellToken[]; rows?: TableCellToken[][]; align?: (string | null)[] };
    const row = (type: string, cells: TableCellToken[]) =>
      helpers.createNode(
        "tableRow",
        {},
        cells.map((cell, index) => {
          const align = table.align?.[index] ?? cell.align;
          const blocks = splitAtImages(helpers.parseInline(cell.tokens));
          return helpers.createNode(type, align ? { align } : {}, blocks);
        }),
      );
    return helpers.createNode("table", undefined, [
      ...(table.header ? [row("tableHeader", table.header)] : []),
      ...(table.rows ?? []).map((cells) => row("tableCell", cells)),
    ]);
  },

  // Cells are not padded to a common width: one long cell would otherwise pad
  // its whole column, which more than doubled some documents.
  renderMarkdown(node, helpers) {
    const rows = (node.content ?? []).map((row) =>
      (row.content ?? []).map((cell) => ({
        text: cellText(cell, (nodes) => helpers.renderChildren(nodes as JSONContent[])),
        isHeader: cell.type === "tableHeader",
        align: cell.attrs?.align as string | null | undefined,
      })),
    );
    const columns = Math.max(0, ...rows.map((row) => row.length));
    if (columns === 0) return "";
    const line = (cells: string[]) => `| ${cells.join(" | ")} |\n`;
    const indexes = Array.from({ length: columns }, (_, index) => index);
    const hasHeader = rows[0]!.some((cell) => cell.isHeader);
    const texts = rows.map((row) => line(indexes.map((index) => row[index]?.text ?? "")));
    const delimiter = line(
      indexes.map((index) => DELIMITERS[rows.map((row) => row[index]?.align).find(Boolean) ?? ""] ?? "---"),
    );
    const head = hasHeader ? texts.shift()! : line(indexes.map(() => ""));
    return `\n${head}${delimiter}${texts.join("")}`;
  },
});

/**
 * Bold that touches CJK text. CommonMark refuses `**怎么读：**正文`: a closing
 * run after punctuation must precede a space. The readonly renderer accepts it
 * (remark-cjk-friendly), and the editor writes it whenever such text is bold.
 */
export const CjkStrong = Extension.create({
  name: "cjkStrong",
  markdownTokenizer: {
    name: "strong",
    level: "inline" as const,
    start: (src: string) => src.indexOf("**"),
    tokenize(src: string, _tokens, lexer) {
      const match = /^\*\*(?![\s*])([^*`\\\n]*[^\s*`\\])\*\*(?!\*)/.exec(src);
      if (!match) return undefined;
      const inner = match[1]!;
      if (!CJK_RE.test(inner) && !CJK_RE.test(src[match[0].length] ?? "")) return undefined;
      return { type: "strong", raw: match[0], text: inner, tokens: lexer.inlineTokens(inner) };
    },
  },
});

/** @tiptap/markdown with this editor's text escaping. */
export const MarkdownWithEscaping = Markdown.extend({
  onBeforeCreate(event) {
    this.parent?.(event);
    installMarkdownTextEscaping(this.storage.manager);
  },
});
