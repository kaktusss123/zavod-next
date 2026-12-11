<script lang="ts">
  let edgeEl = $state<HTMLDivElement | null>(null);
  let clockEl = $state<HTMLDivElement | null>(null);
  let canvasEl = $state<HTMLCanvasElement | null>(null);

  $effect(() => {
    const edge = edgeEl;
    const clock = clockEl;
    const canvas = canvasEl;
    if (
      !edge ||
      !clock ||
      !canvas ||
      typeof window === "undefined" ||
      (typeof navigator !== "undefined" && navigator.userAgent.includes("jsdom"))
    ) {
      return;
    }

    const ctx = canvas.getContext("2d");
    if (!ctx) return;

    const motion =
      typeof window.matchMedia === "function"
        ? window.matchMedia("(prefers-reduced-motion: reduce)")
        : null;

    let frame = 0;
    let width = 0;
    let scale = 0;
    let pixels: ImageData | null = null;
    let points: Array<[number, number, number]> = [];
    let length = 0;
    let disposed = false;

    // Unwrap both 22px top quarter circles into the same arc-length coordinate as the top edge.
    function rebuild(widthCss: number, dpr: number): void {
      width = widthCss;
      scale = dpr;
      const pixelW = Math.max(1, Math.round(width * dpr));
      const pixelH = Math.max(1, Math.round(40 * dpr));
      canvas!.width = pixelW;
      canvas!.height = pixelH;

      const sx = pixelW / width;
      const sy = pixelH / 40;
      const r = 21;
      const arc = (Math.PI * r) / 2;
      const straight = Math.max(0, width - 44);
      length = straight + 2 * arc;
      points = [];
      pixels = ctx!.createImageData(pixelW, pixelH);

      for (let j = 0; j < pixelH; j += 1) {
        for (let i = 0; i < pixelW; i += 1) {
          const x = (i + 0.5) / sx;
          const y = (j + 0.5) / sy;
          const side = Math.min(x, width - x);
          let dist: number;
          let s: number;
          if (side >= 22) {
            dist = Math.abs(y - 1);
            s = arc + x - 22;
          } else {
            const u = 22 - side;
            const v = Math.max(0, 22 - y);
            dist = Math.abs(Math.hypot(u, v) - r);
            s = r * Math.atan2(v, u) - Math.max(0, y - 22);
            if (x > width / 2) {
              s = length - s;
            }
          }

          const coverage =
            Math.min(1, Math.max(0, (1 - dist) * dpr + 0.5)) *
            Math.min(1, Math.max(0, (38 - y) / 16));
          if (!coverage) continue;

          const index = 4 * (j * pixelW + i);
          pixels.data.set([102, 217, 165, 0], index);
          points.push([index + 3, s, coverage]);
        }
      }
    }

    function resolvePhase(): number {
      const animProgress = clock!
        .getAnimations?.()[0]
        ?.effect?.getComputedTiming().progress;
      if (typeof animProgress === "number" && Number.isFinite(animProgress)) {
        return animProgress;
      }
      if (motion?.matches) return 0.5;
      const cycle = (performance.now() % 6000) / 3000;
      return cycle <= 1 ? cycle : 2 - cycle;
    }

    function paint(): void {
      frame = 0;
      if (disposed) return;
      const size = edge!.getBoundingClientRect().width;
      if (!size || size <= 0) return;

      const dpr = window.devicePixelRatio || 1;
      if (size !== width || scale !== dpr || !pixels) {
        rebuild(size, dpr);
      }
      if (!pixels) return;

      const reduced = Boolean(motion?.matches);
      const phase = resolvePhase();
      // Integrate a half-cosine velocity ramp at each end of the path.
      const ramp = 0.22;
      const t = Math.min(phase, 1 - phase);
      const distance =
        t < ramp
          ? (t - (ramp * Math.sin((Math.PI * t) / ramp)) / Math.PI) / 2
          : t - ramp / 2;
      const fraction = distance / (1 - ramp);
      const progress = phase < 0.5 ? fraction : 1 - fraction;

      const end = 5;
      const span = Math.max(0, length - 2 * end);
      const center = end + span * progress;
      const half = Math.max(1, width * 0.2);

      for (const [alphaIndex, s, coverage] of points) {
        const intensity = reduced
          ? 0.55
          : Math.max(0, 1 - Math.abs(s - center) / half);
        pixels.data[alphaIndex] = Math.round(255 * coverage * intensity);
      }
      ctx!.putImageData(pixels, 0, 0);

      if (!reduced && typeof window.requestAnimationFrame === "function") {
        frame = window.requestAnimationFrame(paint);
      }
    }

    function refresh(): void {
      if (frame && typeof window.cancelAnimationFrame === "function") {
        window.cancelAnimationFrame(frame);
        frame = 0;
      }
      paint();
    }

    refresh();

    const ro =
      typeof ResizeObserver !== "undefined"
        ? new ResizeObserver(refresh)
        : null;
    ro?.observe(edge);
    motion?.addEventListener("change", refresh);

    return () => {
      disposed = true;
      if (frame && typeof window.cancelAnimationFrame === "function") {
        window.cancelAnimationFrame(frame);
      }
      ro?.disconnect();
      motion?.removeEventListener("change", refresh);
    };
  });
</script>

<div bind:this={edgeEl} class="zavod-composer-runline" aria-hidden="true">
  <div bind:this={clockEl} class="zavod-composer-runline-bar"></div>
  <canvas bind:this={canvasEl} class="block h-[2.5rem] w-full"></canvas>
</div>
