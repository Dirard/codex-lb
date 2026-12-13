import { z } from "zod";

import { get } from "@/lib/api-client";

export const IMAGE_PERIODS = [1, 7, 30] as const;
export const IMAGE_KEYS_PAGE_SIZE = 50;

const Count = z.number().int().nonnegative();
const ImageMetricsSchema = z.object({
  generations: Count,
  edits: Count,
  failed: Count,
  cancelled: Count,
  costMicrodollars: Count,
});

export const ImageSummarySchema = z.object({
  generatedAt: z.iso.datetime({ offset: true }),
  since: z.iso.datetime({ offset: true }),
  days: z.literal(IMAGE_PERIODS),
  totals: ImageMetricsSchema,
  groups: z.array(z.object({
    id: z.string().nullable(),
    name: z.string(),
    imagesOnly: z.boolean(),
    keyCount: Count,
    usage: ImageMetricsSchema,
  })),
  keys: z.array(z.object({
    id: z.string(),
    name: z.string(),
    prefix: z.string(),
    groupId: z.string().nullable(),
    groupName: z.string().nullable(),
    status: z.string(),
    imagesOnly: z.boolean(),
    effectiveImagesOnly: z.boolean(),
    usage: ImageMetricsSchema,
  })),
  totalKeys: Count,
});

export type ImageSummary = z.infer<typeof ImageSummarySchema>;
export type ImageMetrics = ImageSummary["totals"];
export type ImageSummaryParams = {
  days: ImageSummary["days"];
  offset: number;
  q: string;
  groupId: string;
};

/** Search, group and offset apply only to the keys in the response. */
export function fetchImageSummary(params: ImageSummaryParams, signal: AbortSignal) {
  const search = new URLSearchParams({ days: String(params.days), offset: String(params.offset) });
  if (params.q) search.set("q", params.q);
  if (params.groupId) search.set("groupId", params.groupId);
  return get(`/api/images/summary?${search}`, ImageSummarySchema, { signal });
}
