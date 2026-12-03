"use client";

import { useQuery } from "@tanstack/react-query";
import { useChatStore } from "@multica/core/chat";
import { useCurrentWorkspace } from "@multica/core/paths";
import { projectListOptions } from "@multica/core/projects/queries";
import { selectableProjects } from "@multica/core/projects/archive";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@multica/ui/components/ui/select";
import { useT } from "../../i18n";
import { SettingsRow } from "./settings-layout";

const NONE = "none";

export function DefaultChatProjectRow() {
  const { t } = useT("settings");
  const wsId = useCurrentWorkspace()?.id ?? "";
  const projectId = useChatStore((s) => s.defaultProjectId);
  const setProjectId = useChatStore((s) => s.setDefaultProjectId);
  const { data: projects = [] } = useQuery({ ...projectListOptions(wsId), enabled: !!wsId });
  const options = [
    { value: NONE, label: t(($) => $.chat.default_project_none) },
    ...selectableProjects(projects).map((p) => ({ value: p.id, label: p.title })),
  ];
  const value = options.find((option) => option.value === projectId)?.value ?? NONE;
  const label = t(($) => $.chat.default_project_label);
  return (
    <SettingsRow label={label} size="select">
      <Select
        items={options}
        value={value}
        onValueChange={(next) => {
          if (next) setProjectId(next === NONE ? null : next);
        }}
      >
        <SelectTrigger size="sm" className="w-full" aria-label={label}>
          <SelectValue>{options.find((option) => option.value === value)?.label}</SelectValue>
        </SelectTrigger>
        <SelectContent align="end">
          {options.map((option) => (
            <SelectItem key={option.value} value={option.value}>
              {option.label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </SettingsRow>
  );
}
