import { useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import {
  Trophy,
  History as Clock,
  ScanSearch,
  Play,
  Upload,
  RefreshCw,
} from "lucide-react";
import { useData, runPath, type Suite } from "./api";
import { Breakdown, Standings, History, Errors } from "./boards";
import { RunView } from "./run";
import { Dialog } from "./dialogs";
import { Loading } from "./ui";
import "@fontsource-variable/inter";
import "./style.css";

function App() {
  const [route, navigate] = useState(location.hash);
  const [modal, open] = useState<"import" | "run">();
  const [revision, bump] = useState(0);
  const refresh = () => bump((n) => n + 1);
  const { data, error } = useData<{ benchmarks: Suite[] }>(
    "benchmarks",
    revision,
  );
  const { data: demo } = useData<{ runs: unknown[] }>(
    "runs?source=demo&limit=1",
    revision,
  );
  useEffect(() => {
    const change = () => {
      navigate(location.hash);
      open(undefined);
      window.scrollTo(0, 0);
      refresh();
    };
    window.addEventListener("hashchange", change);
    return () => window.removeEventListener("hashchange", change);
  }, []);
  const [page, param] = route.slice(1).split("/");
  let name = "";
  if (page === "benchmarks" && param) {
    try {
      name = decodeURIComponent(param);
    } catch {
      name = "";
    }
  }
  const run = page === "runs" && param ? Number(param) : 0;
  const section = page === "runs" ? "runs" : page === "errors" ? "errors" : "";
  const title =
    section === "runs"
      ? "Run history"
      : section === "errors"
        ? "Error analysis"
        : "Standings";
  const suites = data?.benchmarks || [];
  const props = { suites, revision };
  return (
    <>
      <header>
        <div className="container">
          <a className="logo" href="#">
            <img src="/mark.svg" alt="" />
            EvalBoard
          </a>
          <nav>
            {(
              [
                ["", Trophy, "Standings"],
                ["runs", Clock, "Run history"],
                ["errors", ScanSearch, "Error analysis"],
              ] as const
            ).map(([key, Icon, label]) => (
              <a
                key={key}
                href={"#" + key}
                aria-current={section === key ? "page" : undefined}
              >
                <Icon size={16} />
                {label}
              </a>
            ))}
          </nav>
          <div className="local">
            <i className={error ? "offline" : ""} />
            {error ? "Disconnected" : "Local"}
            <button
              title="Refresh data"
              aria-label="Refresh data"
              className="plain"
              onClick={refresh}
            >
              <RefreshCw size={15} />
            </button>
          </div>
        </div>
      </header>
      <main className="container" key={route}>
        <div className="heading">
          {!run && !name && (
            <div>
              <h1>{title}</h1>
              <div className="subtitle">
                {section === "runs"
                  ? "Inspect saved runs and imported sessions."
                  : section === "errors"
                    ? "Trace health and failure modes across saved cases."
                    : "Compare model performance across benchmarks."}
                {!!demo?.runs.length && (
                  <span title="This database contains synthetic demo runs">
                    Demo data
                  </span>
                )}
              </div>
            </div>
          )}
          <div className="actions">
            <button disabled={!data} onClick={() => open("run")}>
              <Play size={15} />
              Run bench
            </button>
            <button
              disabled={!data}
              className="primary"
              onClick={() => open("import")}
            >
              <Upload size={16} />
              Import session
            </button>
          </div>
        </div>
        {error ? (
          <Loading error={error} />
        ) : run ? (
          <RunView id={run} revision={revision} />
        ) : name ? (
          <Breakdown name={name} revision={revision} />
        ) : section === "runs" ? (
          <History {...props} />
        ) : section === "errors" ? (
          <Errors {...props} />
        ) : (
          <Standings {...props} refresh={refresh} />
        )}
      </main>
      {modal && (
        <Dialog
          mode={modal}
          suites={suites}
          initial={name}
          close={() => {
            open(undefined);
            refresh();
          }}
          done={(id) => {
            open(undefined);
            location.hash = runPath(id);
          }}
          openRuns={() => {
            open(undefined);
            if (location.hash === "#runs") {
              refresh();
            } else {
              location.hash = "#runs";
              navigate("#runs");
            }
          }}
        />
      )}
    </>
  );
}
createRoot(document.getElementById("root")!).render(<App />);
