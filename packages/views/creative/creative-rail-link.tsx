"use client";

import { useWorkspaceSlug } from "@multica/core/paths";
import { TooltipHint } from "@multica/ui/components/common/tooltip-hint";
import { FilePen } from "@multica/ui/icons";
import { useT } from "../i18n";
import { AppLink, useNavigation } from "../navigation";
import { isPathWithin } from "../layout/panel-nav";

/** Path of the creative studio page inside a workspace. */
export function creativePagePath(slug: string): string {
  return `/${encodeURIComponent(slug)}/creative`;
}

/**
 * The rail's entry to the creative studio. It sits under the sortable spaces
 * rather than among them: the studio is a single embedded page with no panel
 * of its own, so it has no space to join.
 */
export function CreativeRailLink() {
  const { t } = useT("layout");
  const slug = useWorkspaceSlug();
  const { pathname } = useNavigation();
  if (!slug) return null;
  const href = creativePagePath(slug);
  const fullLabel = t(($) => $.rail.creative_full);
  return (
    <TooltipHint label={fullLabel} side="right">
      <AppLink
        href={href}
        newTabTitle={fullLabel}
        draggable={false}
        aria-current={isPathWithin(pathname, href) ? "page" : undefined}
        className="group relative mt-0.5 flex size-12 flex-col items-center justify-center gap-1 rounded-rail-item text-rail-item transition-colors outline-none hover:bg-rail-item-hover hover:text-rail-item-active-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-ring aria-[current=page]:bg-rail-item-active aria-[current=page]:font-medium aria-[current=page]:text-rail-item-active-foreground"
      >
        <FilePen className="size-5" />
        <span className="max-w-full truncate px-0.5 text-micro leading-[14px]">{t(($) => $.rail.creative)}</span>
      </AppLink>
    </TooltipHint>
  );
}
