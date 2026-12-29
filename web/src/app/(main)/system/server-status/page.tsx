"use client";

import * as React from "react";

import { PlusIcon, RefreshCwIcon, ServerIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Progress } from "@/components/ui/progress";
import { api } from "@/lib/api";
import type { ServerStatusInput, ServerStatusListEntry, ServerStatusOverview, ServerStatusPoint } from "@/lib/types";
import { cn } from "@/lib/utils";

function fmtBytes(n: number): string {
  const v = Number(n) || 0;
  if (v >= 1 << 30) return `${(v / (1 << 30)).toFixed(1)} GB`;
  if (v >= 1 << 20) return `${(v / (1 << 20)).toFixed(1)} MB`;
  if (v >= 1 << 10) return `${(v / (1 << 10)).toFixed(1)} KB`;
  return `${Math.round(v)} B`;
}
function fmtRate(n: number): string {
  return `${fmtBytes(n)}/s`;
}
function pct(v: number): string {
  return `${(Number(v) || 0).toFixed(1)}%`;
}

function UsageBar({ label, percent, detail }: { label: string; percent: number; detail?: string }) {
  const p = Math.min(100, Math.max(0, Number(percent) || 0));
  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between text-xs">
        <span>{label}</span>
        <span className="font-medium tabular-nums">{pct(percent)}</span>
      </div>
      <Progress value={p} className="h-2" />
      {detail && <p className="text-muted-foreground text-xs">{detail}</p>}
    </div>
  );
}

function MiniLine({ points, field, color, height = 56 }: { points: ServerStatusPoint[]; field: "cpu" | "mem"; color: string; height?: number }) {
  if (!points || points.length < 2) return <div style={{ height }} />;
  const vals = points.map((p) => Number(p[field]) || 0);
  const max = Math.max(100, ...vals);
  const W = 600;
  const H = height;
  const step = W / (points.length - 1);
  const path = vals
    .map((v, i) => `${i === 0 ? "M" : "L"}${(i * step).toFixed(1)},${(H - (v / max) * H).toFixed(1)}`)
    .join(" ");
  const area = `${path} L${W},${H} L0,${H} Z`;
  return (
    <svg viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" style={{ height, width: "100%" }}>
      <path d={area} fill={color} fillOpacity="0.12" />
      <path d={path} fill="none" stroke={color} strokeWidth="2" vectorEffect="non-scaling-stroke" />
    </svg>
  );
}

const EMPTY_FORM: ServerStatusInput = { id: "", name: "", glances: "http://127.0.0.1:61208", vnstat: "local" };

export default function ServerStatusPage() {
  const [servers, setServers] = React.useState<ServerStatusListEntry[]>([]);
  const [enabled, setEnabled] = React.useState(true);
  const [selected, setSelected] = React.useState("");
  const [overview, setOverview] = React.useState<ServerStatusOverview | null>(null);
  const [history, setHistory] = React.useState<ServerStatusPoint[]>([]);
  const [loading, setLoading] = React.useState(false);
  const [error, setError] = React.useState("");
  const [autoRefresh, setAutoRefresh] = React.useState(true);
  const [dialogOpen, setDialogOpen] = React.useState(false);
  const [form, setForm] = React.useState<ServerStatusInput>(EMPTY_FORM);
  const [saving, setSaving] = React.useState(false);

  const loadServers = React.useCallback(async () => {
    try {
      const res = await api.serverStatusServers();
      const list = Array.isArray(res?.servers) ? res.servers : [];
      setServers(list);
      setEnabled(res?.enabled !== false);
      setSelected((cur) => cur || (list.length ? list[0].server.id : ""));
    } catch (err) {
      setError(err instanceof Error ? err.message : "读取服务器列表失败");
    }
  }, []);

  const loadOverview = React.useCallback(
    async (id: string, silent = false) => {
      if (!id) return;
      if (!silent) setLoading(true);
      try {
        const [ov, hist] = await Promise.all([api.serverStatusOverview(id), api.serverStatusHistory(id)]);
        setOverview(ov?.overview ?? null);
        setHistory(Array.isArray(hist?.points) ? hist.points : []);
        setError("");
      } catch (err) {
        if (!silent) setError(err instanceof Error ? err.message : "读取服务器状态失败");
      } finally {
        if (!silent) setLoading(false);
      }
    },
    [],
  );

  React.useEffect(() => {
    void loadServers();
  }, [loadServers]);
  React.useEffect(() => {
    if (selected) void loadOverview(selected);
  }, [selected, loadOverview]);
  React.useEffect(() => {
    if (!autoRefresh || !selected) return undefined;
    const timer = setInterval(() => {
      if (!document.hidden) {
        void loadOverview(selected, true);
        void loadServers();
      }
    }, 3000);
    return () => clearInterval(timer);
  }, [autoRefresh, selected, loadOverview, loadServers]);

  const currentServer = servers.find((s) => s.server.id === selected)?.server ?? null;
  const ov = overview;
  const online = Boolean(ov?.server?.online);

  function openAdd() {
    setForm(EMPTY_FORM);
    setDialogOpen(true);
  }

  async function saveServer() {
    if (!form.id.trim() || !form.glances.trim()) {
      toast.error("需要 id 与 Glances 地址");
      return;
    }
    setSaving(true);
    try {
      await api.serverStatusSave(form);
      toast.success("服务器已保存");
      setDialogOpen(false);
      await loadServers();
      setSelected(form.id.trim());
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "保存失败");
    } finally {
      setSaving(false);
    }
  }

  async function deleteServer(id: string) {
    try {
      await api.serverStatusDelete(id);
      toast.success("已删除");
      if (selected === id) {
        setSelected("");
        setOverview(null);
        setHistory([]);
      }
      await loadServers();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "删除失败");
    }
  }

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="font-semibold text-xl tracking-tight">服务器状态</h1>
          <p className="text-muted-foreground text-sm">
            查看已登记服务器的 CPU / 内存 / 磁盘 / 网络与月流量（Glances + vnstat）。
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            size="sm"
            variant="outline"
            onClick={() => {
              void loadServers();
              if (selected) void loadOverview(selected);
            }}
            disabled={loading}
          >
            <RefreshCwIcon className={cn(loading && "animate-spin")} />
            刷新
          </Button>
          <Button size="sm" variant={autoRefresh ? "default" : "outline"} onClick={() => setAutoRefresh((v) => !v)}>
            {autoRefresh ? "自动刷新: 开 (3s)" : "自动刷新: 关"}
          </Button>
          <Button size="sm" variant="outline" onClick={openAdd}>
            <PlusIcon />
            添加服务器
          </Button>
        </div>
      </div>

      {!enabled && (
        <div className="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-sm">
          服务器状态未启用：请先添加一台服务器。
        </div>
      )}
      {error && (
        <div className="flex items-center gap-3 rounded-lg border border-destructive/40 bg-destructive/5 px-3 py-2 text-sm text-destructive">
          <span className="flex-1">{error}</span>
          <Button size="sm" variant="outline" onClick={() => selected && void loadOverview(selected)}>
            重试
          </Button>
        </div>
      )}

      <div className="flex flex-wrap gap-2">
        {servers.map(({ server, online: on }) => (
          <button
            key={server.id}
            type="button"
            onClick={() => setSelected(server.id)}
            className={cn(
              "flex items-center gap-2 rounded-lg border px-3 py-1.5 text-sm transition-colors",
              selected === server.id ? "border-primary bg-primary/10 font-medium" : "hover:bg-muted",
            )}
          >
            <ServerIcon className="size-4" />
            <span>{server.name || server.id}</span>
            <span className={cn("inline-block size-2 rounded-full", on ? "bg-emerald-500" : "bg-muted-foreground/40")} />
          </button>
        ))}
        {!servers.length && (
          <p className="text-muted-foreground text-sm">还没有登记服务器：点「添加服务器」，或由部署脚本 POST /api/server-status/register 自动登记。</p>
        )}
      </div>

      {selected && (
        <>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div className="font-medium">{currentServer?.name || selected}</div>
              {currentServer?.glances && <div className="font-mono text-muted-foreground text-xs">{currentServer.glances}</div>}
            </div>
            <div className="flex items-center gap-2">
              {ov && (
                <Badge variant="outline" className={online ? "text-emerald-600" : "text-destructive"}>
                  {online ? "在线" : "离线"}
                </Badge>
              )}
              {currentServer && (
                <Button size="sm" variant="ghost" onClick={() => void deleteServer(selected)}>
                  <Trash2Icon />
                  删除
                </Button>
              )}
            </div>
          </div>

          {ov?.error && (
            <div className="rounded-lg border border-destructive/40 bg-destructive/5 px-3 py-2 text-sm text-destructive">{ov.error}</div>
          )}

          {ov && online && (
            <>
              <div className="flex flex-wrap gap-x-4 gap-y-1 text-muted-foreground text-xs">
                <span>{ov.server.hostname}</span>
                <span>{ov.server.os}</span>
                <span>{ov.server.cpuName}</span>
                <span>已运行：{ov.server.uptime}</span>
              </div>
              <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
                <Card>
                  <CardHeader>
                    <CardTitle className="text-base">CPU</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-2">
                    <div className="font-semibold text-2xl tabular-nums">{pct(ov.cpu.total)}</div>
                    <p className="text-muted-foreground text-xs">
                      {ov.cpu.cores} 核 · user {pct(ov.cpu.user)} · sys {pct(ov.cpu.system)} · iowait {pct(ov.cpu.iowait)}
                    </p>
                    <MiniLine points={history} field="cpu" color="#3266e3" />
                  </CardContent>
                </Card>
                <Card>
                  <CardHeader>
                    <CardTitle className="text-base">内存</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-2">
                    <div className="font-semibold text-2xl tabular-nums">{pct(ov.mem.percent)}</div>
                    <p className="text-muted-foreground text-xs">
                      {fmtBytes(ov.mem.used)} / {fmtBytes(ov.mem.total)} · 可用 {fmtBytes(ov.mem.available)}
                    </p>
                    <MiniLine points={history} field="mem" color="#13a10e" />
                  </CardContent>
                </Card>
                <Card>
                  <CardHeader>
                    <CardTitle className="text-base">负载</CardTitle>
                  </CardHeader>
                  <CardContent className="grid grid-cols-3 gap-2 text-center">
                    {(
                      [
                        ["1 min", ov.load.min1],
                        ["5 min", ov.load.min5],
                        ["15 min", ov.load.min15],
                      ] as const
                    ).map(([label, v]) => (
                      <div key={label}>
                        <div className="text-muted-foreground text-xs">{label}</div>
                        <div className="font-semibold text-lg tabular-nums">{Number(v || 0).toFixed(2)}</div>
                      </div>
                    ))}
                  </CardContent>
                </Card>
                <Card>
                  <CardHeader>
                    <CardTitle className="text-base">磁盘</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-3">
                    {ov.fs.map((f) => (
                      <UsageBar
                        key={f.mount}
                        label={`${f.mount} (${f.device})`}
                        percent={f.percent}
                        detail={`${fmtBytes(f.used)} / ${fmtBytes(f.size)} · 剩余 ${fmtBytes(f.free)}`}
                      />
                    ))}
                    {!ov.fs.length && <span className="text-muted-foreground text-xs">—</span>}
                  </CardContent>
                </Card>
                <Card className="md:col-span-2">
                  <CardHeader>
                    <CardTitle className="text-base">网络</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-3">
                    {ov.net.map((n) => (
                      <div key={n.iface} className="space-y-0.5 text-sm">
                        <div className="flex items-center justify-between">
                          <span className="font-medium">{n.iface}</span>
                          <span className="text-xs">
                            ↓ {fmtRate(n.rxRate)} · ↑ {fmtRate(n.txRate)}
                          </span>
                        </div>
                        <div className="text-muted-foreground text-xs">
                          Σ ↓ {fmtBytes(n.rxTotal)} · ↑ {fmtBytes(n.txTotal)}
                        </div>
                      </div>
                    ))}
                    {!ov.net.length && <span className="text-muted-foreground text-xs">—</span>}
                    {ov.traffic && (
                      <div className="space-y-0.5 border-t pt-2 text-sm">
                        <div className="font-medium">流量 (vnstat · {ov.traffic.iface || "—"})</div>
                        {ov.traffic.hasDay ? (
                          <div className="text-xs">
                            今日 ↓ {fmtBytes(ov.traffic.dayRx)} · ↑ {fmtBytes(ov.traffic.dayTx)}
                          </div>
                        ) : (
                          <div className="text-muted-foreground text-xs">今日流量采集中…</div>
                        )}
                        {ov.traffic.hasMonth ? (
                          <div className="text-xs">
                            本月 ↓ {fmtBytes(ov.traffic.monthRx)} · ↑ {fmtBytes(ov.traffic.monthTx)}
                          </div>
                        ) : (
                          <div className="text-muted-foreground text-xs">本月流量采集中…</div>
                        )}
                      </div>
                    )}
                  </CardContent>
                </Card>
              </div>
            </>
          )}

          {!ov && !loading && <p className="text-muted-foreground text-sm">暂无数据</p>}
        </>
      )}

      <Dialog open={dialogOpen} onOpenChange={setDialogOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>添加服务器</DialogTitle>
            <DialogDescription>Glances 需在该服务器上以 REST API (v4) 暴露，例如 http://127.0.0.1:61208。</DialogDescription>
          </DialogHeader>
          <div className="space-y-3">
            <div className="space-y-1">
              <Label htmlFor="ss-id">ID</Label>
              <Input
                id="ss-id"
                value={form.id}
                onChange={(e) => setForm((f) => ({ ...f, id: e.target.value }))}
                placeholder="gopro-vps（小写字母/数字/-/_）"
              />
            </div>
            <div className="space-y-1">
              <Label htmlFor="ss-name">名称</Label>
              <Input
                id="ss-name"
                value={form.name}
                onChange={(e) => setForm((f) => ({ ...f, name: e.target.value }))}
                placeholder="GO PRO 主 VPS"
              />
            </div>
            <div className="space-y-1">
              <Label htmlFor="ss-glances">Glances URL</Label>
              <Input
                id="ss-glances"
                value={form.glances}
                onChange={(e) => setForm((f) => ({ ...f, glances: e.target.value }))}
                placeholder="http://127.0.0.1:61208"
              />
            </div>
            <div className="space-y-1">
              <Label htmlFor="ss-user">认证用户名（可空）</Label>
              <Input
                id="ss-user"
                value={form.auth?.username ?? ""}
                onChange={(e) => setForm((f) => ({ ...f, auth: { ...(f.auth ?? {}), username: e.target.value } }))}
              />
            </div>
            <div className="space-y-1">
              <Label htmlFor="ss-pwfile">密码文件（可空）</Label>
              <Input
                id="ss-pwfile"
                value={form.auth?.password_file ?? ""}
                onChange={(e) => setForm((f) => ({ ...f, auth: { ...(f.auth ?? {}), password_file: e.target.value } }))}
              />
            </div>
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setDialogOpen(false)}>
              取消
            </Button>
            <Button onClick={() => void saveServer()} disabled={saving}>
              {saving ? "保存中…" : "保存"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
