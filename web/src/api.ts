import { useEffect, useState } from "react";

export type Suite = {
  name: string;
  file?: string;
  description?: string;
  case_count?: number;
  run_count: number;
  cases?: { id: string; checks: string[] }[];
};
export type Session = {
  path: string;
  source: string;
  project?: string;
  session_id?: string;
  model?: string;
  prompt_preview?: string;
  modified_at: string;
};
export type Project = {
  dir: string;
  name: string;
  folder: string;
  source: string;
  session_count: number;
  nested_count?: number;
  imported_count: number;
  oldest_at: string;
  newest_at: string;
};
export type ProjectSession = Session & {
  project_dir: string;
  already_imported?: boolean;
};
export type ProjectPreview = {
  total: number;
  new_count: number;
  already_imported: number;
  sessions: ProjectSession[];
};
export type BatchItemResult = {
  path: string;
  project?: string;
  session_id?: string;
  status: "imported" | "skipped" | "failed";
  run_id?: number;
  reason?: string;
  error?: string;
};
export type BatchImportResult = {
  total: number;
  imported: number;
  skipped: number;
  failed: number;
  results: BatchItemResult[];
};
export type Variant = { model: string; runner: string; effort: string };
type Usage = {
  input_tokens?: number;
  output_tokens?: number;
  cost_usd?: number;
};
type Metrics = {
  findings: number;
  valid: number;
  plausible: number;
  wrong: number;
  unreviewed: number;
  recall_pct: number;
  wrong_pct: number;
  ground_truth: number;
  matched_truth: number;
};
export type Ranking = Variant & {
  score_pct: number;
  wrong_pct: number;
  avg_duration_ms: number;
  total_tokens: number;
  total_cost_usd: number;
  latest_run_id: number;
};
export type Standing = Ranking & {
  run_count: number;
  case_count: number;
  benchmarks: Record<string, { score_pct: number; runs: number }>;
};
export type Bug = {
  id: string;
  title: string;
  description?: string;
  severity?: string;
};
export type Benchmark = {
  suite_name: string;
  description: string;
  variants: (Ranking & {
    runs: number;
    cases: number;
    passed: number;
    review?: Metrics;
  })[];
  runs: Run[];
  ground_truth_by_case: Record<string, Bug[]>;
};
export type Run = Variant & {
  id: number;
  suite_name: string;
  started_at: string;
  duration_ns: number;
  source: string;
  repo?: string;
  commit_sha?: string;
  passed: number;
  failed: number;
  errored: number;
  total: number;
  usage: Usage;
  ungraded?: boolean;
};
export type Detail = Run & { cases: Case[]; review_metrics?: Metrics };
export type Finding = {
  id: number;
  title: string;
  detail?: string;
  file_path?: string;
  line?: number;
  label: string;
  ground_truth_id?: string;
};
export type Span = {
  id: number;
  kind: string;
  name: string;
  start_ns: number;
  duration_ns: number;
  input?: string;
  output?: string;
  failed?: boolean;
  usage: Usage;
};
export type Case = {
  id: number;
  case_id: string;
  status: string;
  duration_ns: number;
  output_text: string;
  diff?: string;
  error_msg?: string;
  usage: Usage;
  health: {
    tool_calls: number;
    failed_tool_calls: number;
    retry_loops: number;
  };
  spans?: Span[];
  verdicts?: { Check: string; Pass: boolean; Detail: string }[];
  tags?: { id: number; span_id?: number; tag: string; note?: string }[];
  findings?: Finding[];
  review_metrics?: Metrics;
};
export type Analysis = {
  total_cases: number;
  failed_cases: number;
  total_failed_tool_calls: number;
  total_retry_loops: number;
  tags: { tag: string; count: number }[] | null;
};

export async function request<T>(
  path: string,
  method = "GET",
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  const response = await fetch("/api/" + path, {
    signal,
    method,
    body: JSON.stringify(body),
    headers: body ? { "Content-Type": "application/json" } : {},
  });
  if (!response.ok)
    throw new Error(
      (await response.json().catch(() => null))?.error ||
        "Request failed (" + response.status + ")",
    );
  return response.status === 204 ? (undefined as T) : response.json();
}

export function useData<T>(path: string, revision = 0) {
  const [result, set] = useState<{ path: string; data?: T; error?: string }>({
    path,
  });
  useEffect(() => {
    const controller = new AbortController();
    request<T>(path, "GET", undefined, controller.signal)
      .then((data) => set({ path, data }))
      .catch((e) => {
        if (!controller.signal.aborted) set({ path, error: e.message });
      });
    return () => controller.abort();
  }, [path, revision]);
  return result.path === path ? result : { path };
}
export const suitePath = (name: string) =>
  "benchmarks/" + encodeURIComponent(name);
export const runPath = (id: number) => "#runs/" + id;
