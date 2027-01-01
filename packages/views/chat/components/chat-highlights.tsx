"use client";

import { useEffect, useId, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { api } from "@multica/core/api";
import { useWorkspacePaths } from "@multica/core/paths";
import { Highlighter, Pencil } from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { IconButton } from "@multica/ui/components/common/icon-button";
import { Dialog, DialogContent, DialogTitle } from "@multica/ui/components/ui/dialog";
import { Textarea } from "@multica/ui/components/ui/textarea";
import { useT, useLocale } from "../../i18n";
import { useNavigation } from "../../navigation";
import { annotationRange, findAnnotationSource, type captureCommentSelection } from "../../issues/components/comment-annotation-selection";

type Scope = { workspaceId: string; sessionId: string };
type Row = Awaited<ReturnType<typeof api.listChatHighlights>>[number];
export type HighlightSelection = NonNullable<ReturnType<typeof captureCommentSelection>>;
type Change = Parameters<typeof api.writeChatHighlight>[2];

function useHighlights(workspaceId: string, sessionId?: string) {
  return useQuery({
    queryKey: ["chat", workspaceId, "highlights", sessionId ?? "all"],
    queryFn: () => api.listChatHighlights({ workspaceId }, sessionId),
    retry: false,
    staleTime: 0,
  });
}

function useWrite({ workspaceId, sessionId }: Scope, done: () => void) {
  const qc = useQueryClient();
  const { t } = useT("chat");
  return useMutation({
    mutationFn: (change: Change) => api.writeChatHighlight({ workspaceId }, sessionId, change),
    onSuccess: () => {
      done();
      return qc.invalidateQueries({ queryKey: ["chat", workspaceId, "highlights"] });
    },
    onError: () => toast.error(t(($) => $.highlights.error)),
  });
}

function Editor({ scope, row, selection, close }: {
  scope: Scope; row?: Row; selection?: HighlightSelection; close: () => void;
}) {
  const { t } = useT("chat");
  const [note, setNote] = useState(row?.note ?? "");
  const write = useWrite(scope, close);
  return <Dialog open onOpenChange={(open) => { if (!open && !write.isPending) close(); }}>
    <DialogContent>
      <DialogTitle>{t(($) => $.highlights.note)}</DialogTitle>
      <blockquote className="max-h-40 overflow-auto whitespace-pre-wrap break-words border-l-2 border-warning pl-3 text-body">{row?.quote ?? selection?.quote}</blockquote>
      <Textarea aria-label={t(($) => $.highlights.note)} maxLength={4000} value={note} onChange={(e) => setNote(e.target.value)} />
      <div className="flex justify-end gap-2">
        {row && <Button variant="ghost" className="mr-auto text-destructive" disabled={write.isPending}
          onClick={() => write.mutate({ method: "DELETE", id: row.id })}>{t(($) => $.highlights.remove)}</Button>}
        <Button disabled={write.isPending} onClick={() => {
          if (row) write.mutate({ method: "PATCH", id: row.id, note });
          else if (selection) write.mutate(createChange(selection, note));
        }}>{t(($) => $.highlights.save)}</Button>
      </div>
    </DialogContent>
  </Dialog>;
}

function createChange(s: HighlightSelection, note: string): Change {
  return { method: "POST", message_id: s.sourceCommentId, start_offset: s.start,
    quote: s.quote, prefix: s.prefix, suffix: s.suffix, note };
}

export function HighlightActions({ selection, dismiss, onNote, ...scope }: Scope & { selection: HighlightSelection; dismiss: () => void; onNote: () => void }) {
  const { t } = useT("chat");
  const write = useWrite(scope, dismiss);
  const tooLong = selection.quote.length > 4000;
  return <>
    <Button variant="ghost" size="sm" disabled={write.isPending || tooLong}
      onMouseDown={(e) => e.preventDefault()} onClick={() => write.mutate(createChange(selection, ""))}>
      <Highlighter />{t(($) => $.highlights.add)}
    </Button>
    {!tooLong && <Button variant="ghost" size="sm" onMouseDown={(e) => e.preventDefault()}
      onClick={() => {
        onNote();
        dismiss();
      }}><Pencil />{t(($) => $.highlights.note)}</Button>}
  </>;
}

export function HighlightLayer({ card, draft, clear, targetHighlight, ...scope }: Scope & { targetHighlight?: string | null; card: HTMLElement; draft: HighlightSelection | null; clear: () => void }) {
  const { data } = useHighlights(scope.workspaceId, scope.sessionId);
  const lastJump = useRef<string | null>(null);
  const name = "saved-" + useId().replace(/[^a-zA-Z0-9-]/g, "");
  const [editor, setEditor] = useState<{ row?: Row; selection?: HighlightSelection } | null>(null);
  useEffect(() => {
    if (!data?.length || typeof Highlight === "undefined" || !CSS.highlights) return;
    const anchors = new Map<Range, Row>();
    let frame = 0;
    const refresh = () => {
      anchors.clear();
      for (const row of data) {
        const root = findAnnotationSource(card, row.message_id);
        if (!root) continue;
        const range = annotationRange(root, { ...row, sourceCommentId: row.message_id, sourceActorName: row.agent_name, start: row.start_offset }, false, true);
        if (!range) continue;
        anchors.set(range, row);
        if (targetHighlight?.split(".")[0] === row.id && targetHighlight !== lastJump.current) {
          cancelAnimationFrame(frame);
          frame = requestAnimationFrame(() => {
            const scroll = root.closest<HTMLElement>("[data-tab-scroll-root]");
            if (!root.isConnected || !scroll) return;
            lastJump.current = targetHighlight;
            scroll.scrollTop += range.getBoundingClientRect().top - scroll.getBoundingClientRect().top - scroll.clientHeight / 3;
          });
        }
      }
      CSS.highlights.set(name, new Highlight(...anchors.keys()));
    };
    refresh();
    const observer = new MutationObserver(refresh);
    observer.observe(card, { childList: true, subtree: true, characterData: true });
    function click(e: MouseEvent) {
      if (!window.getSelection()?.isCollapsed || !(e.target instanceof Element) || e.target.closest("a,button")) return;
      for (const [range, row] of anchors) {
        if (e.target.closest<HTMLElement>("[data-comment-content]")?.dataset.commentContent !== row.message_id) continue;
        if (Array.from(range.getClientRects()).some((r) => e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top && e.clientY <= r.bottom)) {
          setEditor({ row });
          return;
        }
      }
    }
    card.addEventListener("click", click);
    return () => { cancelAnimationFrame(frame); card.removeEventListener("click", click); observer.disconnect(); CSS.highlights.delete(name); };
  }, [card, data, name, targetHighlight]);
  return <>
    <style>{`::highlight(${name}) { background-color: color-mix(in srgb, var(--warning) 32%, transparent); }`}</style>
    {draft && <Editor scope={scope} selection={draft} close={clear} />}
    {editor && <Editor scope={scope} {...editor} close={() => setEditor(null)} />}
  </>;
}

export function HighlightLibrary({ workspaceId }: { workspaceId: string }) {
  const { t } = useT("chat");
  const [open, setOpen] = useState(false);
  return <>
    <IconButton label={t(($) => $.highlights.title)} tooltipSide="bottom" onClick={() => setOpen(true)}><Highlighter /></IconButton>
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogTitle>{t(($) => $.highlights.title)}</DialogTitle>
        {open && <LibraryRows workspaceId={workspaceId} close={() => setOpen(false)} />}
      </DialogContent>
    </Dialog>
  </>;
}

function LibraryRows({ workspaceId, close }: { workspaceId: string; close: () => void }) {
  const { t } = useT("chat");
  const { data, isError } = useHighlights(workspaceId);
  const [row, setRow] = useState<Row | null>(null);
  const locale = useLocale();
  const paths = useWorkspacePaths();
  const { push } = useNavigation();
  return <div className="max-h-[60vh] divide-y overflow-y-auto">
    {isError ? t(($) => $.highlights.error) : data?.length === 0 ? t(($) => $.highlights.empty) : null}
    {data?.map((item) => <div className="flex items-start gap-2 py-3" key={item.id}>
      <button type="button" className="min-w-0 flex-1 text-left hover:text-brand" onClick={() => {
        close();
        push(`${paths.chatSession(item.session_id)}&message=${encodeURIComponent(item.message_id)}&highlight=${encodeURIComponent(item.id)}.${Date.now()}`);
      }}>
        <span className="block truncate text-caption text-muted-foreground">{item.title || item.agent_name} · {new Date(item.created_at).toLocaleDateString(locale)}</span>
        <span className="block whitespace-pre-wrap break-words text-body">{item.quote}</span>
        {item.note && <span className="mt-1 block whitespace-pre-wrap break-words border-l-2 border-warning pl-2 text-caption">{item.note}</span>}
      </button>
      <IconButton label={t(($) => $.highlights.note)} onClick={() => setRow(item)}><Pencil /></IconButton>
    </div>)}
    {row && <Editor row={row} scope={{ workspaceId, sessionId: row.session_id }} close={() => setRow(null)} />}
  </div>;
}
