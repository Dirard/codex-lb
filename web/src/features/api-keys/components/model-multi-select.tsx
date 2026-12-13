import { useCallback, useMemo, useState } from "react";
import { ChevronsUpDown, X } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { useModels } from "@/features/api-keys/hooks/use-models";

function isImageModel(id: string) {
  return id.toLowerCase().startsWith("gpt-image-");
}

export type ModelMultiSelectProps = {
  value: string[];
  onChange: (value: string[]) => void;
  placeholder?: string;
  imagesOnly?: boolean;
  /**
   * The model ids to offer; the group administrator's editor passes its
   * summary's models and never reads the administrator's model catalog.
   */
  options?: string[];
};

export function ModelMultiSelect({
  value,
  onChange,
  placeholder,
  imagesOnly = false,
  options,
}: ModelMultiSelectProps) {
  const { t } = useTranslation();
  const allModels = t(imagesOnly ? "imageAccess.allModels" : "apiKeys.modelSelect.all");
  const placeholderLabel = placeholder ?? allModels;
  const catalog = useModels(options === undefined);
  const models = useMemo(() => {
    if (options) return options.map((id) => ({ id, name: id }));
    const available = catalog.data ?? [];
    if (!imagesOnly) return available;
    // The Images API default need not be listed in the Codex model catalog.
    const images = available.filter((model) => isImageModel(model.id));
    const id = "gpt-image-2";
    return images.some((model) => model.id === id) ? images : [{ id, name: id }, ...images];
  }, [options, catalog.data, imagesOnly]);
  const isLoading = options === undefined && catalog.isLoading;
  const [search, setSearch] = useState("");

  const filtered = useMemo(() => {
    if (!search.trim()) return models;
    const q = search.toLowerCase();
    return models.filter(
      (m) => m.id.toLowerCase().includes(q) || m.name.toLowerCase().includes(q),
    );
  }, [models, search]);

  const selectedSet = useMemo(() => new Set(value), [value]);

  const toggle = useCallback(
    (modelId: string) => {
      if (selectedSet.has(modelId)) {
        onChange(value.filter((v) => v !== modelId));
      } else {
        onChange([...value, modelId]);
      }
    },
    [selectedSet, value, onChange],
  );

  const remove = useCallback(
    (modelId: string) => {
      onChange(value.filter((v) => v !== modelId));
    },
    [value, onChange],
  );

  const selectAll = useCallback(() => {
    onChange([]);
  }, [onChange]);

  const label =
    value.length === 0 ? placeholderLabel : t("apiKeys.modelSelect.selected", { count: value.length });

  return (
    <div className="space-y-1.5">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            type="button"
            variant="outline"
            className="w-full justify-between font-normal"
            disabled={isLoading}
          >
            <span className="truncate text-left">{isLoading ? t("apiKeys.modelSelect.loading") : label}</span>
            <ChevronsUpDown className="ml-1 size-4 shrink-0 opacity-50" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" className="w-[var(--radix-dropdown-menu-trigger-width)] max-h-64">
          <div className="px-2 py-1.5">
            <Input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder={t("apiKeys.modelSelect.search")}
              className="h-7 text-xs"
              onClick={(e) => e.stopPropagation()}
              onKeyDown={(e) => e.stopPropagation()}
            />
          </div>
          <DropdownMenuSeparator />
          <DropdownMenuCheckboxItem
            checked={value.length === 0}
            onCheckedChange={selectAll}
            onSelect={(e) => e.preventDefault()}
          >
            {allModels}
          </DropdownMenuCheckboxItem>
          <DropdownMenuSeparator />
          {filtered.map((model) => (
            <DropdownMenuCheckboxItem
              key={model.id}
              checked={selectedSet.has(model.id)}
              onCheckedChange={() => toggle(model.id)}
              onSelect={(e) => e.preventDefault()}
            >
              {model.id}
            </DropdownMenuCheckboxItem>
          ))}
          {filtered.length === 0 ? (
            <div className="px-2 py-1.5 text-xs text-muted-foreground">{t("apiKeys.modelSelect.empty")}</div>
          ) : null}
        </DropdownMenuContent>
      </DropdownMenu>

      {value.length > 0 ? (
        <div className="flex flex-wrap gap-1">
          {value.map((modelId) => (
            <Badge key={modelId} variant="secondary" className="gap-1 text-xs">
              {modelId}
              <button
                type="button"
                className="hover:text-foreground ml-0.5"
                onClick={() => remove(modelId)}
              >
                <X className="size-3" />
              </button>
            </Badge>
          ))}
        </div>
      ) : null}
      {imagesOnly && value.length > 0 && !value.some(isImageModel) ? (
        <p role="alert" className="text-xs text-amber-700 dark:text-amber-300">{t("imageAccess.modelWarning")}</p>
      ) : null}
    </div>
  );
}
