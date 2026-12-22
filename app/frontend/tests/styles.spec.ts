import { expect, test } from "@playwright/test";
import { readFileSync } from "node:fs";

const css = readFileSync(new URL("../src/styles.css", import.meta.url), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
const themes = { light: ":root {", dark: ':root[data-resolved-theme="dark"] {' };

function block(selector: string): string {
  const start = css.indexOf(selector);
  expect(start, selector).toBeGreaterThanOrEqual(0);
  return css.slice(start, css.indexOf("}", start) + 1);
}

function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((at) => {
    const channel = parseInt(hex.slice(at, at + 2), 16) / 255;
    return channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a: string, b: string): number {
  const [low, high] = [luminance(a), luminance(b)].sort((x, y) => x - y);
  return (high + 0.05) / (low + 0.05);
}

const surfaces = ["page", "rail", "raised", "hover", "selected"];
/** Each group: foreground tokens, the backgrounds they appear on, and the WCAG 2.2 AA minimum. */
const pairs: [string[], string[], number][] = [
  [["ink", "ink-2", "ink-3", "danger"], surfaces, 4.5],
  [["ink", "ink-2", "ink-3", "accent-ink"], ["accent-tint"], 4.5],
  [["accent-ink", "warn"], ["page", "raised", "hover", "selected"], 4.5],
  [["danger"], ["danger-tint"], 4.5],
  [["ink", "ink-2", "danger", "accent-ink"], ["line"], 4.5], // hovered buttons and filters
  [["on-accent"], ["accent", "accent-hover", "danger-fill"], 4.5],
  [["line-strong"], surfaces, 3],
];

for (const [theme, selector] of Object.entries(themes)) {
  test(`${theme} colour tokens meet WCAG AA contrast`, () => {
    const tokens = new Map([...block(selector).matchAll(/--([\w-]+):\s*(#[0-9a-f]{6});/g)].map((match) => [match[1], match[2]]));
    for (const [foregrounds, backgrounds, minimum] of pairs) {
      for (const foreground of foregrounds) {
        for (const background of backgrounds) {
          const ratio = contrast(tokens.get(foreground)!, tokens.get(background)!);
          expect.soft(ratio, `--${foreground} on --${background}`).toBeGreaterThanOrEqual(minimum);
        }
      }
    }
  });
}

test("colours exist only in the token blocks", () => {
  const rest = Object.values(themes).reduce((text, selector) => text.replace(block(selector), ""), css);
  expect(rest.match(/#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix)\(|:\s*(?:white|black)\b/gi) ?? []).toEqual([]);
});

test("both themes define the same tokens", () => {
  const names = (selector: string) => [...block(selector).matchAll(/--([\w-]+):/g)].map((match) => match[1]).sort();
  expect(names(themes.dark)).toEqual(names(themes.light));
});
