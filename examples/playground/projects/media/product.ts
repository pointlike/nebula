// The same small vector originals are available to each independent catalog run.
export const finishes = [
  { sku: "MUG-PINE", color: "#216859" },
  { sku: "MUG-CLAY", color: "#b95130" },
  { sku: "MUG-LAKE", color: "#305c91" },
]

export function mug(size: number, colors: string[]) {
  const loop = colors.length > 1
    ? `<animate attributeName="fill" values="${colors.join(";")}" calcMode="discrete" dur="6s" repeatCount="indefinite"/>`
    : ""
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}" viewBox="0 0 240 240">
  <title>Summit enamel camp mug</title>
  <rect width="240" height="240" fill="#faf2e2"/>
  <ellipse cx="121" cy="188" rx="85" ry="9" fill="#e1cfb0"/>
  <g fill="${colors[0]}">
    ${loop}
    <path fill-rule="evenodd" d="M154 81h23a39 39 0 0 1 0 78h-23z M154 95v50h23a25 25 0 0 0 0-50z"/>
    <path d="M42 64h128v100q0 24-24 24H66q-24 0-24-24Z"/>
  </g>
  <rect x="37" y="58" width="138" height="12" rx="6" fill="#223331"/>
  <circle cx="127" cy="108" r="9" fill="#f3bd63"/>
  <path d="M72 144l26-39 18 27 9-12 17 24Z" fill="#faf2e2"/>
</svg>`
}

export function preview() {
  return mug(640, finishes.map(finish => finish.color))
}
