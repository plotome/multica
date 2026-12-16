// @vitest-environment node
import { describe, expect, it } from "vitest";
import { rewriteDesktopPdfPreviewHeaders } from "./pdf-preview-csp";

describe("rewriteDesktopPdfPreviewHeaders", () => {
  const pdfUrl =
    "https://api.example.test/api/attachments/11111111-2222-3333-4444-555555555555/signed-download?exp=9999999999&sig=abc";
  const baseCsp =
    "default-src 'none'; img-src 'self' data:; media-src 'self'; frame-ancestors 'self' https://app.example.test; object-src 'none'; base-uri 'none'; form-action 'none'";

  it("appends file: to frame-ancestors for application/pdf signed-download subFrames", () => {
    const updated = rewriteDesktopPdfPreviewHeaders({
      url: pdfUrl,
      resourceType: "subFrame",
      responseHeaders: {
        "Content-Type": ["application/pdf"],
        "Content-Security-Policy": [baseCsp],
      },
    });

    expect(updated).toBeDefined();
    const csp = updated?.["Content-Security-Policy"]?.[0] ?? "";
    expect(csp).toContain("frame-ancestors 'self' https://app.example.test file:");
    expect(csp).toContain("default-src 'none'");
    expect(csp).toContain("object-src 'none'");
  });

  it("does not relax CSP for non-PDF responses such as disguised HTML", () => {
    const updated = rewriteDesktopPdfPreviewHeaders({
      url: pdfUrl,
      resourceType: "subFrame",
      responseHeaders: {
        "Content-Type": ["text/html; charset=utf-8"],
        "Content-Security-Policy": [baseCsp],
      },
    });
    expect(updated).toBeUndefined();
  });

  it("does not relax CSP for cookie-authenticated /download or non-subFrame requests", () => {
    expect(
      rewriteDesktopPdfPreviewHeaders({
        url: "https://api.example.test/api/attachments/11111111-2222-3333-4444-555555555555/download",
        resourceType: "subFrame",
        responseHeaders: {
          "Content-Type": ["application/pdf"],
          "Content-Security-Policy": [baseCsp],
        },
      }),
    ).toBeUndefined();

    expect(
      rewriteDesktopPdfPreviewHeaders({
        url: pdfUrl,
        resourceType: "mainFrame",
        responseHeaders: {
          "Content-Type": ["application/pdf"],
          "Content-Security-Policy": [baseCsp],
        },
      }),
    ).toBeUndefined();
  });
});
