"use client";

import { creativePath, useWorkspaceSlug } from "@multica/core/paths";
import { TooltipHint } from "@multica/ui/components/common/tooltip-hint";
import { FilePen } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../i18n";
import { AppLink, useNavigation } from "../navigation";
import { resolveClickIntent } from "../navigation/click-intent";
import { isPathWithin } from "../layout/panel-nav";

/**
 * The rail's entry to the creative studio. It sits under the sortable spaces
 * rather than among them: the studio is a single embedded page with no panel
 * of its own, so it has no space to join.
 */
export function CreativeRailLink({ showLabel = false }: { showLabel?: boolean }) {
  const { t } = useT("layout");
  const slug = useWorkspaceSlug();
  const { pathname } = useNavigation();
  if (!slug) return null;
  const href = creativePath(slug);
  const current = isPathWithin(pathname, href);
  const fullLabel = t(($) => $.rail.creative_full);
  return (
    <TooltipHint label={fullLabel} side="right" delay={showLabel ? undefined : 0}>
      <AppLink
        href={href}
        newTabTitle={fullLabel}
        draggable={false}
        aria-current={current ? "page" : undefined}
        // Already there: the bare address would only add a history entry for
        // the manuscript that is open.
        onClick={(e) => {
          if (current && resolveClickIntent(e) === "push" && !e.shiftKey) e.preventDefault();
        }}
        className={cn(
          "group relative flex items-center justify-center rounded-rail-item text-rail-item transition-colors outline-none hover:bg-rail-item-hover hover:text-rail-item-active-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-ring aria-[current=page]:bg-rail-item-active aria-[current=page]:font-medium aria-[current=page]:text-rail-item-active-foreground",
          showLabel ? "mt-0.5 size-12 flex-col gap-1" : "mt-1.5 size-8",
        )}
      >
        <FilePen className={showLabel ? "size-5" : "size-4"} />
        {showLabel ? (
          <span className="max-w-full truncate px-0.5 text-micro leading-[14px]">{t(($) => $.rail.creative)}</span>
        ) : (
          <span className="sr-only">{fullLabel}</span>
        )}
      </AppLink>
    </TooltipHint>
  );
}

/**
 * The same entry in the Multica 1.0 single sidebar, which has no rail: a row,
 * or an icon in its collapsed state, drawn with the caller's icon styling.
 */
export function CreativeSidebarLink({
  collapsedClassName,
}: {
  collapsedClassName?: (current: boolean) => string;
}) {
  const { t } = useT("layout");
  const slug = useWorkspaceSlug();
  const { pathname } = useNavigation();
  if (!slug) return null;
  const href = creativePath(slug);
  const current = isPathWithin(pathname, href);
  const label = t(($) => $.rail.creative_full);
  const link = (
    <AppLink
      href={href}
      newTabTitle={label}
      data-mc="nav-item"
      aria-label={collapsedClassName ? label : undefined}
      aria-current={current ? "page" : undefined}
      onClick={(e) => {
        if (current && resolveClickIntent(e) === "push" && !e.shiftKey) e.preventDefault();
      }}
      className={
        collapsedClassName?.(current) ??
        cn(
          "flex h-7 items-center gap-2 rounded-nav-item px-2 text-label transition-colors outline-none focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-ring",
          current
            ? "bg-sidebar-accent font-medium text-sidebar-accent-foreground"
            : "text-sidebar-foreground hover:bg-sidebar-accent/60 hover:text-foreground",
        )
      }
    >
      {collapsedClassName ? (
        <FilePen aria-hidden="true" className="size-[16px]" />
      ) : (
        <>
          <span className="flex size-4 shrink-0 items-center justify-center">
            <FilePen
              aria-hidden="true"
              className={cn("size-[15px] shrink-0", current ? "text-foreground" : "text-muted-foreground")}
            />
          </span>
          <span className="min-w-0 flex-1 truncate">{label}</span>
        </>
      )}
    </AppLink>
  );
  return collapsedClassName ? (
    <TooltipHint label={label} side="right">
      {link}
    </TooltipHint>
  ) : (
    link
  );
}
