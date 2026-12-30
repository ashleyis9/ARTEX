"use client";

import * as React from "react";

import Link from "next/link";

import { ActivityIcon, CpuIcon, HardDriveIcon, MemoryStickIcon, ServerIcon, WifiIcon, XIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { t } from "@/i18n";
import { api } from "@/lib/api";
import { setVisibleInterval } from "@/lib/polling";
import type { ServerStatusListEntry, ServerStatusOverview, ServerStatusTask } from "@/lib/types";
import { cn } from "@/lib/utils";

function fmtBytes(n: number): string {
  const v = Number(n) || 0;
  if (v >= 1 << 30) return `${(v / (1 << 30)).toFixed(1)} GB`;
  if (v >= 1 << 20) return `${(v / (1 << 20)).toFixed(1)} MB`;
  if (v >= 1 << 10) return `${(v / (1 << 10)).toFixed(1)} KB`;
  return `${Math.round(v)} B`;
}
function pct(v: number): string {
  return `${(Number(v) || 0).toFixed(1)}%`;
}
function barColor(p: number): string {
  if (p >= 90) return "bg-red-500";
  if (p >= 75) return "bg-amber-500";
  return "bg-emerald-500";
}
function MiniBar({ value }: { value: number }) {
  const v = Math.min(100, Math.max(0, Number(value) || 0));
  return (
    <span className="relative flex h-1.5 flex-1 overflow-hidden rounded-full bg-muted">
      <span className={cn("h-full rounded-full transition-all", barColor(v))} style={{ width: `${v}%` }} />
    </span>
  );
}
function fmtTokens(n: number): string {
  const v = Number(n) || 0;
  if (v >= 1_000_000) return `${(v / 1_000_000).toFixed(1)}M`;
  if (v >= 1_000) return `${(v / 1_000).toFixed(1)}K`;
  return String(Math.round(v));
}
function fmtDuration(sec: number): string {
  const v = Math.max(0, Math.round(Number(sec) || 0));
  const h = Math.floor(v / 3600);
  const m = Math.floor((v % 3600) / 60);
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m ${v % 60}s`;
  return `${v}s`;
}
const TASK_STATUS_LABEL: Record<string, string> = {
  running: "running",
  created: "created",
  paused: "paused",
  queued: "queued",
};

// ServerStatusWidget is a floating status dock mounted over every page: a
// compact chip (one dot per registered server + worst CPU/mem) that expands to
// the live overview of each server (CPU / memory / load / disk / net / vnstat).
// It renders nothing while server-status is disabled or has no servers, so it
// costs nothing on installs that never configured Glances.
export function ServerStatusWidget() {
  const [servers, setServers] = React.useState<ServerStatusListEntry[]>([]);
  const [enabled, setEnabled] = React.useState(false);
  const [overviews, setOverviews] = React.useState<Record<string, ServerStatusOverview>>({});
  const [tasks, setTasks] = React.useState<ServerStatusTask[]>([]);
  const [open, setOpen] = React.useState(false);
  const [hidden, setHidden] = React.useState(false);

  React.useEffect(() => {
    setHidden(window.localStorage.getItem("artex-server-status-hidden") === "1");
  }, []);

  const refresh = React.useCallback(async () => {
    try {
      const res = await api.serverStatusServers();
      const list = Array.isArray(res?.servers) ? res.servers : [];
      setServers(list);
      setEnabled(res?.enabled !== false && list.length > 0);
      // Running-task resources are independent of host server registration:
      // fetch them even when no Glances server is configured yet.
      api.serverStatusTasks().then(setTasks).catch(() => undefined);
      if (!list.length) return;
      const all = await api.serverStatusOverviewAll();
      const map: Record<string, ServerStatusOverview> = {};
      for (const ov of all?.overviews ?? []) {
        if (ov?.server?.id) map[ov.server.id] = ov;
      }
      setOverviews(map);
    } catch {
      // transient poll failures keep the last snapshot
    }
  }, []);

  React.useEffect(() => {
    if (hidden) return undefined;
    void refresh();
    return setVisibleInterval(refresh, 5000);
  }, [refresh, hidden]);

  if (hidden || (!enabled && tasks.length === 0)) return null;

  const primary = servers.find((s) => overviews[s.server.id]?.server?.online) ?? servers[0];
  const ov = primary ? overviews[primary.server.id] : undefined;
  const onlineCount = servers.filter((s) => s.online).length;
  const worstMem = Math.max(0, ...Object.values(overviews).map((o) => (o?.server?.online ? o.mem?.percent ?? 0 : 0)));
  const worstCpu = Math.max(0, ...Object.values(overviews).map((o) => (o?.server?.online ? o.cpu?.total ?? 0 : 0)));

  function dismiss() {
    window.localStorage.setItem("artex-server-status-hidden", "1");
    setHidden(true);
  }

  return (
    <div className="fixed bottom-4 right-4 z-50 print:hidden">
      {!open ? (
        <button
          type="button"
          onClick={() => setOpen(true)}
          className="flex items-center gap-2 rounded-full border bg-background/90 px-3 py-1.5 text-xs shadow-lg backdrop-blur transition-colors hover:bg-muted"
          title={t("Server status")}
        >
          <ServerIcon className="size-3.5" />
          <span className={cn("inline-block size-2 rounded-full", onlineCount === servers.length ? "bg-emerald-500" : "bg-amber-500")} />
          {servers.length > 0 && <span className="font-medium">{onlineCount}/{servers.length}</span>}
          {ov?.server?.online && (
            <span className="hidden text-muted-foreground sm:inline">
              CPU {pct(worstCpu)} · MEM {pct(worstMem)}
            </span>
          )}
          {tasks.length > 0 && (
            <span className="text-muted-foreground">
              · {t("Tasks")} {tasks.length}
            </span>
          )}
        </button>
      ) : (
        <div className="w-[min(92vw,380px)] overflow-hidden rounded-xl border bg-background/95 shadow-2xl backdrop-blur">
          <div className="flex items-center justify-between gap-2 border-b px-3 py-2">
            <Link href="/system/server-status" className="flex items-center gap-1.5 font-medium text-sm hover:underline">
              <ServerIcon className="size-4" />
              {t("Server status")}
            </Link>
            <div className="flex items-center gap-1">
              <Button size="sm" variant="ghost" className="h-6 px-1.5" onClick={() => setOpen(false)}>
                <XIcon className="size-3.5" />
              </Button>
            </div>
          </div>
          <div className="max-h-[60vh] space-y-3 overflow-y-auto p-3">
            {servers.map(({ server, online }) => {
              const o = overviews[server.id];
              const on = Boolean(o?.server?.online ?? online);
              return (
                <div key={server.id} className="space-y-1.5">
                  <div className="flex items-center justify-between gap-2">
                    <div className="min-w-0">
                      <div className="truncate font-medium text-sm">{server.name || server.id}</div>
                      {o?.server?.hostname && <div className="truncate text-muted-foreground text-xs">{o.server.hostname} · {o.server.os}</div>}
                    </div>
                    <Badge variant="outline" className={on ? "border-emerald-500/50 text-emerald-600" : "border-destructive/50 text-destructive"}>
                      {on ? t("Online") : t("Offline")}
                    </Badge>
                  </div>
                  {o?.error && <div className="text-destructive text-xs">{o.error}</div>}
                  {o && on && (
                    <div className="space-y-1.5 text-xs">
                      <div className="flex items-center gap-2">
                        <CpuIcon className="size-3.5 shrink-0 text-muted-foreground" />
                        <span className="w-9 shrink-0 tabular-nums">{pct(o.cpu.total)}</span>
                        <MiniBar value={o.cpu.total} />
                        <span className="w-20 shrink-0 text-right text-muted-foreground">{o.cpu.cores} {t("cores")}</span>
                      </div>
                      <div className="flex items-center gap-2">
                        <MemoryStickIcon className="size-3.5 shrink-0 text-muted-foreground" />
                        <span className="w-9 shrink-0 tabular-nums">{pct(o.mem.percent)}</span>
                        <MiniBar value={o.mem.percent} />
                        <span className="w-20 shrink-0 text-right text-muted-foreground">{fmtBytes(o.mem.used)}</span>
                      </div>
                      {(o.fs ?? []).map((f) => (
                        <div key={f.mount} className="flex items-center gap-2">
                          <HardDriveIcon className="size-3.5 shrink-0 text-muted-foreground" />
                          <span className="w-9 shrink-0 tabular-nums">{pct(f.percent)}</span>
                          <MiniBar value={f.percent} />
                          <span className="w-28 shrink-0 truncate text-right text-muted-foreground">{f.mount} · {fmtBytes(f.used)}/{fmtBytes(f.size)}</span>
                        </div>
                      ))}
                      {(o.net ?? []).map((n) => (
                        <div key={n.iface} className="flex items-center gap-2 text-muted-foreground">
                          <WifiIcon className="size-3.5 shrink-0" />
                          <span className="truncate">{n.iface}</span>
                          <span className="ml-auto tabular-nums">↓ {fmtBytes(n.rxRate)}/s · ↑ {fmtBytes(n.txRate)}/s</span>
                        </div>
                      ))}
                      <div className="flex items-center gap-2 text-muted-foreground">
                        <ActivityIcon className="size-3.5 shrink-0" />
                        <span>load {o.load.min1.toFixed(2)} / {o.load.min5.toFixed(2)} / {o.load.min15.toFixed(2)}</span>
                        {o.traffic?.hasDay && (
                          <span className="ml-auto tabular-nums">↓ {fmtBytes(o.traffic.dayRx)} ↑ {fmtBytes(o.traffic.dayTx)}</span>
                        )}
                      </div>
                    </div>
                  )}
                  {!on && !o?.error && <div className="text-muted-foreground text-xs">—</div>}
                </div>
              );
            })}
            {tasks.length > 0 && (
              <div className="space-y-2 border-t pt-3">
                <div className="font-medium text-xs text-muted-foreground">
                  {t("Running tasks")} · {tasks.length}
                </div>
                {tasks.map((task) => {
                  const tokens = (task.tokens?.input_tokens ?? 0) + (task.tokens?.output_tokens ?? 0);
                  const findings = task.findings ? task.findings.critical + task.findings.high + task.findings.medium + task.findings.low : 0;
                  const hasBox = (task.containers?.length ?? 0) > 0 || (task.container_cpu_percent ?? 0) > 0 || (task.container_mem_usage ?? 0) > 0;
                  return (
                    <div key={task.id} className="space-y-0.5">
                      <div className="flex items-center gap-2">
                        <span className="truncate font-medium text-xs">#{task.id} {task.name || task.id}</span>
                        <Badge variant="outline" className={cn(
                          "ml-auto shrink-0",
                          task.status === "running" ? "border-emerald-500/50 text-emerald-600" : task.status === "paused" ? "border-amber-500/50 text-amber-600" : "text-muted-foreground",
                        )}>
                          {TASK_STATUS_LABEL[task.status] ?? task.status}
                        </Badge>
                      </div>
                      <div className="flex flex-wrap gap-x-3 gap-y-0.5 text-muted-foreground text-xs">
                        {(task.run_seconds ?? 0) > 0 && <span>{t("Elapsed")} {fmtDuration(task.run_seconds ?? 0)}</span>}
                        {task.goals_total > 0 && <span>{t("Goals")} {task.goals_met}/{task.goals_total}</span>}
                        {task.in_flight > 0 && <span>{t("In flight")} {task.in_flight}</span>}
                        {findings > 0 && <span>{t("Findings")} {findings}</span>}
                        {tokens > 0 && <span>tokens {fmtTokens(tokens)}</span>}
                      </div>
                      {hasBox && (
                        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs">
                          <CpuIcon className="size-3.5 shrink-0 text-muted-foreground" />
                          <span className="tabular-nums">{pct(task.container_cpu_percent ?? 0)}</span>
                          <MiniBar value={task.container_cpu_percent ?? 0} />
                          <MemoryStickIcon className="size-3.5 shrink-0 text-muted-foreground" />
                          <span className="tabular-nums">{fmtBytes(task.container_mem_usage ?? 0)}</span>
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </div>
          <div className="flex items-center justify-between border-t px-3 py-1.5 text-xs">
            <Link href="/system/server-status" className="text-muted-foreground hover:underline">
              {t("Open page")}
            </Link>
            <button type="button" onClick={dismiss} className="text-muted-foreground hover:underline">
              {t("Hide")}
            </button>
          </div>
        </div>
      )}
    </div>
  );
}
