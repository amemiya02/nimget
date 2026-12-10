import { memo, useId } from "react";

/** Sparkline draws the recent total download speed as a smooth gradient curve
 * with a subtle midline reference and glowing live endpoint beacon. */
export default memo(function Sparkline({ values }: { values: number[] }) {
  const gradId = useId();
  const width = 184;
  const height = 38;
  const padTop = 5;
  const padRight = 5;
  // The curve starts at the first real sample, so a fresh start is not a long
  // flat line.
  const seen = values.findIndex((v) => v > 0);
  const first = Math.max(0, seen - 1);
  if (seen < 0 || values.length - first < 2) return <svg className="sparkline" aria-hidden="true" />;
  const max = Math.max(1, ...values) * 1.15; // headroom above the peak
  const shown = values.slice(first);
  const drawW = width - padRight;
  const step = drawW / (shown.length - 1);
  const pts = shown.map((v, i) => [i * step, height - 1 - (v / max) * (height - padTop - 2)]);
  // Catmull-Rom through the samples, as cubic Béziers.
  let line = `M${pts[0][0].toFixed(2)},${pts[0][1].toFixed(2)}`;
  for (let i = 0; i < pts.length - 1; i++) {
    const [p0, p1, p2, p3] = [pts[i - 1] ?? pts[i], pts[i], pts[i + 1], pts[i + 2] ?? pts[i + 1]];
    const c1 = [p1[0] + (p2[0] - p0[0]) / 6, Math.min(height - 1, Math.max(padTop, p1[1] + (p2[1] - p0[1]) / 6))];
    const c2 = [p2[0] - (p3[0] - p1[0]) / 6, Math.min(height - 1, Math.max(padTop, p2[1] - (p3[1] - p1[1]) / 6))];
    line += ` C${c1[0].toFixed(2)},${c1[1].toFixed(2)} ${c2[0].toFixed(2)},${c2[1].toFixed(2)} ${p2[0].toFixed(2)},${p2[1].toFixed(2)}`;
  }
  const last = pts[pts.length - 1];
  const midY = (height / 2).toFixed(1);
  return (
    <svg className="sparkline" viewBox={`0 0 ${width} ${height}`} preserveAspectRatio="none" aria-hidden="true">
      <defs>
        <linearGradient id={gradId} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" className="spark-stop-top" />
          <stop offset="100%" className="spark-stop-bottom" />
        </linearGradient>
      </defs>
      <line x1="0" y1={midY} x2={drawW} y2={midY} className="guide" vectorEffect="non-scaling-stroke" />
      <path d={`${line} L${last[0].toFixed(2)},${height} L${pts[0][0].toFixed(2)},${height} Z`} fill={`url(#${gradId})`} />
      <path d={line} className="line" vectorEffect="non-scaling-stroke" />
      <circle cx={last[0].toFixed(2)} cy={last[1].toFixed(2)} r="4.2" className="dot-halo" />
      <circle cx={last[0].toFixed(2)} cy={last[1].toFixed(2)} r="2.2" className="dot-core" />
    </svg>
  );
});
