"use client";

import * as React from "react";

import { cn } from "@/lib/utils";

// GalaxyBackdrop renders a full-bleed deep-space backdrop: a high-resolution
// galaxy plate that drifts slowly, an OPTIONAL twinkling star canvas on top and
// a soft vignette. Purely decorative: pointer-events-none, aria-hidden.
// honors prefers-reduced-motion by freezing the animations.
export function GalaxyBackdrop({
  className,
  stars = true,
  dim = 0,
}: {
  className?: string;
  stars?: boolean;
  /** 0–1 darkening overlay for text legibility. */
  dim?: number;
}) {
  const canvasRef = React.useRef<HTMLCanvasElement | null>(null);

  React.useEffect(() => {
    if (!stars) return;
    const canvas = canvasRef.current;
    if (!canvas) return;
    const ctx = canvas.getContext("2d");
    if (!ctx) return;
    const reduced =
      typeof window !== "undefined" && window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;

    let raf = 0;
    let w = 0;
    let h = 0;
    let dpr = 1;
    type Star = { x: number; y: number; r: number; base: number; phase: number; speed: number; tint: [number, number, number] };
    let list: Star[] = [];

    const resize = () => {
      const rect = canvas.getBoundingClientRect();
      dpr = Math.min(window.devicePixelRatio || 1, 2);
      w = Math.max(1, Math.floor(rect.width));
      h = Math.max(1, Math.floor(rect.height));
      canvas.width = Math.floor(w * dpr);
      canvas.height = Math.floor(h * dpr);
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      const count = Math.min(180, Math.max(40, Math.floor((w * h) / 12000)));
      const tints: [number, number, number][] = [
        [255, 255, 255],
        [210, 225, 255],
        [255, 238, 215],
        [200, 180, 255],
        [170, 215, 255],
      ];
      list = Array.from({ length: count }, () => ({
        x: Math.random() * w,
        y: Math.random() * h,
        r: Math.random() < 0.85 ? Math.random() * 0.9 + 0.3 : Math.random() * 1.6 + 0.9,
        base: Math.random() * 0.55 + 0.25,
        phase: Math.random() * Math.PI * 2,
        speed: Math.random() * 0.0012 + 0.0004,
        tint: tints[Math.floor(Math.random() * tints.length)],
      }));
    };

    const draw = (t: number) => {
      ctx.clearRect(0, 0, w, h);
      for (const s of list) {
        const twinkle = reduced ? s.base : s.base + Math.sin(s.phase + t * s.speed) * 0.35;
        const a = Math.max(0, Math.min(1, twinkle));
        const [r, g, b] = s.tint;
        ctx.beginPath();
        ctx.fillStyle = `rgba(${r},${g},${b},${a.toFixed(3)})`;
        ctx.arc(s.x, s.y, s.r, 0, Math.PI * 2);
        ctx.fill();
        if (s.r > 1.2) {
          // faint halo for the few big stars
          const grad = ctx.createRadialGradient(s.x, s.y, 0, s.x, s.y, s.r * 5);
          grad.addColorStop(0, `rgba(${r},${g},${b},${(a * 0.35).toFixed(3)})`);
          grad.addColorStop(1, `rgba(${r},${g},${b},0)`);
          ctx.fillStyle = grad;
          ctx.beginPath();
          ctx.arc(s.x, s.y, s.r * 5, 0, Math.PI * 2);
          ctx.fill();
        }
      }
      if (!reduced) raf = requestAnimationFrame(draw);
    };

    resize();
    draw(0);
    const onResize = () => {
      resize();
      if (reduced) draw(0);
    };
    window.addEventListener("resize", onResize);
    return () => {
      cancelAnimationFrame(raf);
      window.removeEventListener("resize", onResize);
    };
  }, [stars]);

  return (
    <div aria-hidden className={cn("pointer-events-none absolute inset-0 overflow-hidden", className)}>
      {/* Drifting high-resolution galaxy plate (oversized so the pan never shows edges). */}
      <div className="galaxy-drift absolute -inset-[8%]">
        {/* eslint-disable-next-line @next/next/no-img-element */}
        <img
          src="/galaxy.png"
          alt=""
          draggable={false}
          className="h-full w-full object-cover select-none"
        />
      </div>
      {stars && <canvas ref={canvasRef} className="absolute inset-0 h-full w-full" />}
      {/* Soft color bloom */}
      <div className="galaxy-aurora absolute inset-0 mix-blend-screen" />
      {dim > 0 && <div className="absolute inset-0 bg-black" style={{ opacity: dim }} />}
      {/* Edge vignette to ground the content */}
      <div className="absolute inset-0 bg-[radial-gradient(ellipse_at_center,transparent_35%,rgba(3,5,16,0.72)_100%)]" />
    </div>
  );
}
