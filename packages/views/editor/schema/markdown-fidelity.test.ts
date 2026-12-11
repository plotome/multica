import { afterEach, describe, expect, it } from "vitest";
import { Editor } from "@tiptap/core";
import { MarkdownManager } from "@tiptap/markdown";
import { createEditorExtensions } from "../extensions";
import { preprocessMarkdown } from "../utils/preprocess";
import { MARKDOWN_CHUNK_THRESHOLD } from "../utils/parse-markdown-chunked";
import { createDocumentCodec } from "./codec";

const codec = createDocumentCodec();
const save = (markdown: string) => codec.ydocToMarkdown(codec.createYDoc(markdown));

let editor: Editor | null = null;
afterEach(() => {
  editor?.destroy();
  editor = null;
  document.body.innerHTML = "";
});

function saveFromEditor(markdown: string) {
  const element = document.createElement("div");
  document.body.appendChild(element);
  editor = new Editor({
    element,
    extensions: createEditorExtensions({
      placeholder: "",
      enableSlashCommands: false,
      onUploadFileRef: { current: undefined },
    }),
  });
  editor.commands.setContent(preprocessMarkdown(markdown, { cdnDomain: "", preserveSource: true }), {
    contentType: "markdown",
  });
  return editor.getMarkdown().trim();
}

const table = (...cells: string[]) => `| a | b |\n| --- | --- |\n| ${cells.join(" | ")} |`;

describe("Markdown saved back exactly", () => {
  const cases: [string, string][] = [
    ["frontmatter", "---\ntitle: Sample\nlink: https://example.com/a\ntags: [a, b]\n---\n\nBody."],
    ["a custom callout", "> [!lock]\n> Keep **this**."],
    ["a callout with a title", "> [!NOTE] Title\n> Body."],
    ["a footnote", "Text[^1] goes on.\n\n[^1]: The note, https://example.com/n."],
    ["footnotes with continuation", "Text[^a] and[^b].\n\n[^a]: One.\n\n    More of one.\n[^b]: Two."],
    ["wiki links and embeds", "See [[folder/page|Page]] and ![[clip.m4a#t=1,2]]."],
    ["block comments", "Before.\n\n<!-- note\n\nover lines -->\n\nAfter."],
    ["inline comments", "Text <!--c:1-->marked<!--/c:1--> end."],
    ["a comment showing a fence", "<!-- ```js -->\n\nAfter."],
    ["CJK bold after punctuation", "**怎么读：**正文和**“引”**后文。"],
    ["inline math", "Let $E=mc^2$ and $\\alpha_1$."],
    ["plain text with Markdown characters", "claim_id A -> B & C, 3 < 4, [todo] item"],
    ["a compact table", table("short", "a much longer cell than its header")],
    ["pipes in cells", table("x \\| y", "`p \\| q`")],
    ["an image in a cell", table("x", "![](clip.m4a)")],
    ["an unused link definition", "Text.\n\n[spare]: https://example.com/spare"],
  ];

  it.each(cases)("%s, by the collaboration server", (_name, markdown) => {
    expect(save(markdown)).toBe(markdown);
  });

  it.each(cases)("%s, by the editor", (_name, markdown) => {
    expect(saveFromEditor(markdown)).toBe(markdown);
  });
});

describe("content that used to be lost", () => {
  it("keeps text on both sides of an image", () => {
    expect(save("before ![alt](x.png) after")).toBe("before\n\n![alt](x.png)\n\nafter");
    expect(save(table("x", "before ![](x.png) after"))).toContain("before<br>![](x.png)<br>after");
  });

  it("resolves references in table cells and keeps their definitions", () => {
    const saved = save(`${table("x", "[S01]")}\n\n[S01]: https://example.com/s01`);
    expect(saved).toContain("| [S01](https://example.com/s01) |");
    expect(saved).toContain("\n[S01]: https://example.com/s01");
    expect(save(saved)).toBe(saved);
  });

  it("resolves references far from their definitions in a long document", () => {
    const filler = Array(400).fill("A paragraph of filler text.").join("\n\n");
    expect(filler.length).toBeGreaterThan(MARKDOWN_CHUNK_THRESHOLD);
    expect(save(`See [S01].\n\n${filler}\n\n[S01]: https://example.com/s01`)).toContain(
      "See [S01](https://example.com/s01).",
    );
  });
});

describe("content that must stay what it is", () => {
  const types = (markdown: string) => codec.parse(markdown).content!.map((node) => node.type);

  it.each(["$100~$120", "costs $5k (about A$)", "$HOME and $PATH", "$HOME/$USER", "约 $5，合 A$"])(
    "reads %s as text",
    (markdown) => {
      expect(JSON.stringify(codec.parse(markdown))).not.toContain("inlineMath");
    },
  );

  it("does not read a divider followed by text as frontmatter", () => {
    expect(types("---\n\ntitle: x\n\n---")).toEqual(["horizontalRule", "paragraph", "horizontalRule"]);
  });

  it("leaves code alone", () => {
    const fence = "```md\n---\na: b\n---\n<!-- c -->\n[^1]: x\n[s]: https://example.com\n```";
    expect(save(fence)).toBe(fence);
    expect(save("`<!-- c -->` and `$x$`")).toBe("`<!-- c -->` and `$x$`");
  });

  it("escapes text that would become syntax", () => {
    for (const text of ["*a*", "_a_", "[a](b)", "`a`", "<b>a</b>", "a~~b~~", "&lt;", "> a", "[x][y]", "[a]: b"]) {
      const saved = codec.serialize({ type: "doc", content: [{ type: "paragraph", content: [{ type: "text", text }] }] });
      expect(codec.parse(saved).content?.[0]?.content, saved).toEqual([{ type: "text", text }]);
    }
  });

  it("escapes brackets inside a link's text", () => {
    const markdown = "[\\[x\\]](https://example.com)";
    expect(save(markdown)).toBe(markdown);
  });
});

it("has the @tiptap/markdown method the text escaping replaces", () => {
  expect((MarkdownManager.prototype as unknown as Record<string, unknown>).encodeTextForMarkdown).toBeTypeOf("function");
});
