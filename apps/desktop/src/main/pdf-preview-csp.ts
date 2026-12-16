/**
 * Allows packaged Electron Desktop (`file://` renderer origin) to embed
 * signed-download PDF responses inside `<iframe src>` for native Chromium
 * PDFium Range streaming without relaxing the server's web CSP for browsers.
 *
 * Scoped strictly to `subFrame` responses on `/api/attachments/{id}/signed-download`
 * whose normalized `Content-Type` is `application/pdf`. Non-PDF payloads (such
 * as HTML disguised with a `.pdf` filename) are never relaxed.
 */

const SIGNED_DOWNLOAD_PATH_RE = /^\/api\/attachments\/[^/]+\/signed-download$/;

function normalizeMimeType(raw: string | undefined): string {
  if (!raw) return "";
  const semi = raw.indexOf(";");
  return (semi >= 0 ? raw.slice(0, semi) : raw).trim().toLowerCase();
}

function getHeaderValues(
  headers: Record<string, string[]>,
  targetName: string,
): { key: string; values: string[] } | undefined {
  const lower = targetName.toLowerCase();
  for (const [key, values] of Object.entries(headers)) {
    if (key.toLowerCase() === lower) {
      return { key, values };
    }
  }
  return undefined;
}

function allowFileFrameAncestor(csp: string): string {
  return csp
    .split(";")
    .map((rawDirective) => {
      const directive = rawDirective.trim();
      if (!/^frame-ancestors(\s|$)/i.test(directive)) {
        return rawDirective;
      }
      const tokens = directive.split(/\s+/);
      if (tokens.some((t) => t.toLowerCase() === "file:")) {
        return rawDirective;
      }
      if (tokens.length === 2 && tokens[1]?.toLowerCase() === "'none'") {
        return " frame-ancestors file:";
      }
      return `${rawDirective} file:`;
    })
    .join(";");
}

export function rewriteDesktopPdfPreviewHeaders(details: {
  url: string;
  resourceType?: string;
  responseHeaders?: Record<string, string[]>;
}): Record<string, string[]> | undefined {
  if (details.resourceType !== "subFrame" || !details.responseHeaders) {
    return undefined;
  }

  let parsed: URL;
  try {
    parsed = new URL(details.url);
  } catch {
    return undefined;
  }
  if (!SIGNED_DOWNLOAD_PATH_RE.test(parsed.pathname)) {
    return undefined;
  }

  const contentType = getHeaderValues(details.responseHeaders, "content-type");
  if (!contentType || normalizeMimeType(contentType.values[0]) !== "application/pdf") {
    return undefined;
  }

  const cspHeader = getHeaderValues(details.responseHeaders, "content-security-policy");
  if (!cspHeader || cspHeader.values.length === 0) {
    return undefined;
  }

  const rewritten = cspHeader.values.map(allowFileFrameAncestor);
  if (rewritten.every((val, i) => val === cspHeader.values[i])) {
    return undefined;
  }

  return {
    ...details.responseHeaders,
    [cspHeader.key]: rewritten,
  };
}
