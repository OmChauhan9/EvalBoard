import { type ReactNode } from "react";
import {
  Bot,
  Braces,
  ClipboardCheck,
  FolderGit2,
  GitPullRequest,
  Layers,
  ListChecks,
  Wrench,
  ChevronDown,
  ChevronRight,
  LoaderCircle,
  CircleAlert,
} from "lucide-react";
import type { Run, Variant } from "./api";
import { runPath } from "./api";

export const sources: Record<string, string> = {
  demo: "Demo",
  import: "Imported",
  api: "API",
  cli: "CLI",
};
export const suiteName = (name: string) =>
  (
    ({
      "oss-fixes": "OSS Fixes",
      "code-review": "Code Reviews",
      "refactor-dsa": "Refactor / DSA",
    }) as Record<string, string>
  )[name] ?? name.replaceAll("-", " ").replace(/\b\w/g, (l) => l.toUpperCase());
export const modelName = (v: Variant) =>
  (
    ({
      "gemini-4-neon": "Gemini 4 Neon",
      "claude-sonnet-4-6": "Claude Sonnet 4.6",
      "claude-opus": "Claude Opus",
      "mock-model": "Mock",
    }) as Record<string, string>
  )[v.model] ||
  v.model ||
  v.runner;
export const pct = (n: number) => n.toFixed(1) + "%";
export const tokens = (n: number) => (n ? n.toLocaleString("en-US") : "—");
export const total = (u: Run["usage"]) =>
  (u.input_tokens || 0) + (u.output_tokens || 0);
export const cost = (n?: number) =>
  n ? "$" + n.toFixed(n < 0.01 ? 4 : 3) : "—";
export function duration(ns: number) {
  const ms = ns / 1e6;
  if (ms >= 60000)
    return (
      Math.floor(ms / 60000) + "m " + Math.floor((ms % 60000) / 1000) + "s"
    );
  if (ms >= 1000) return (ms / 1000).toFixed(2) + "s";
  if (ms > 0 && ms < 1) return "<1ms";
  return Math.round(ms) + "ms";
}
export const date = (s: string) =>
  new Date(s).toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "numeric",
    minute: "2-digit",
  });
export const variantKey = (v: Variant) =>
  JSON.stringify([v.runner, v.model, v.effort]);
export function SuiteIcon({ name }: { name: string }) {
  const Icon =
    (
      {
        "oss-fixes": GitPullRequest,
        "code-fix": Wrench,
        "code-review": ClipboardCheck,
        "my-projects": FolderGit2,
        "rule-follow": ListChecks,
        "refactor-dsa": Braces,
      } as Record<string, typeof Layers>
    )[name] || Layers;
  return <Icon size={17} />;
}
export function Model({
  v,
  compact = false,
}: {
  v: Variant;
  compact?: boolean;
}) {
  const name = modelName(v);
  return (
    <span
      className="model"
      title={[v.model, v.runner, v.effort].filter(Boolean).join(" · ")}
    >
      {/^claude/i.test(name) ? (
        <svg viewBox="0 0 24 24" aria-hidden="true">
          {Array.from({ length: 12 }, (_, i) => (
            <path
              key={i}
              transform={"rotate(" + i * 30 + " 12 12)"}
              d="M11 12 10.5 1 13 1.7 13 12Z"
              fill="#ed936d"
            />
          ))}
        </svg>
      ) : /^gemini/i.test(name) ? (
        <svg viewBox="0 0 24 24" aria-hidden="true">
          <path
            d="M12 0Q13 10 24 12Q13 13 12 24Q11 14 0 12Q10 11 12 0"
            fill="#88acff"
          />
        </svg>
      ) : (
        <Bot />
      )}
      <span>
        {name}
        {!compact && (
          <small>
            {(
              {
                agy: "Antigravity",
                claude: "Claude Code",
                mock: "Mock runner",
              } as Record<string, string>
            )[v.runner] || v.runner}
          </small>
        )}
      </span>
    </span>
  );
}
export function Loading({ error }: { error?: string }) {
  return error ? (
    <div className="notice bad" role="alert">
      <CircleAlert size={17} />
      {error}
      <button onClick={() => location.reload()}>Retry</button>
    </div>
  ) : (
    <div className="notice" role="status">
      <LoaderCircle className="spin" size={18} />
      Loading…
    </div>
  );
}
export function Select({
  label,
  value,
  change,
  children,
  icon,
}: {
  label: string;
  value: string;
  change: (value: string) => void;
  children: ReactNode;
  icon?: ReactNode;
}) {
  return (
    <div className={"select " + (icon ? "with-icon" : "")}>
      {icon}
      <select
        aria-label={label}
        value={value}
        onChange={(e) => change(e.target.value)}
      >
        {children}
      </select>
      <ChevronDown size={14} />
    </div>
  );
}
export function SourceFilter({
  source,
  set,
}: {
  source: string;
  set: (s: string) => void;
}) {
  return (
    <Select
      label="Run source"
      icon={<Layers size={15} />}
      value={source}
      change={set}
    >
      <option value="">All runs</option>
      {Object.entries(sources).map(([k, v]) => (
        <option value={k} key={k}>
          {v}
        </option>
      ))}
    </Select>
  );
}
export function Score({ value }: { value: number }) {
  return (
    <span className="score">
      {pct(value)}
      <span className="track">
        <i style={{ width: value + "%" }} />
      </span>
    </span>
  );
}
export function Status({ status }: { status: string }) {
  const state = status.toLowerCase();
  return (
    <span
      className={
        "status " +
        (state === "pass" ? "good" : state === "ungraded" ? "muted" : "bad")
      }
    >
      {state}
    </span>
  );
}
export function RunTable({ runs }: { runs: Run[] }) {
  if (!runs.length) return <p className="empty">No runs match this view.</p>;
  return (
    <div className="table">
      <table>
        <thead>
          <tr>
            <th>Run</th>
            <th>Benchmark</th>
            <th>Model</th>
            <th>Source</th>
            <th>Checks</th>
            <th>Time</th>
            <th>Started</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {runs.map((r) => (
            <tr key={r.id} onClick={() => (location.hash = runPath(r.id))}>
              <td>
                <a href={runPath(r.id)}>#{r.id}</a>
              </td>
              <td>{suiteName(r.suite_name)}</td>
              <td>
                <Model v={r} compact />{" "}
                <small className="effort">{r.effort}</small>
              </td>
              <td>{sources[r.source] || r.source}</td>
              <td
                className={
                  r.ungraded ? "muted" : r.failed + r.errored ? "bad" : "good"
                }
              >
                {r.ungraded ? "Ungraded" : r.passed + " / " + r.total + " pass"}
              </td>
              <td>{duration(r.duration_ns)}</td>
              <td title={new Date(r.started_at).toLocaleString()}>
                {date(r.started_at)}
              </td>
              <td>
                <ChevronRight />
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
