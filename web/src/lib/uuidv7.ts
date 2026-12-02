let lastMs = 0;
let lastSeq = 0;

/**
 * Generates an RFC 9562 UUIDv7 string with monotonic sub-millisecond ordering.
 */
export function uuidv7(): string {
  const bytes = new Uint8Array(16);
  fillRandomBytes(bytes);

  let now = Date.now();
  if (now === lastMs) {
    lastSeq = (lastSeq + 1) & 0x0fff;
    if (lastSeq === 0) {
      now += 1;
    }
  } else if (now < lastMs) {
    now = lastMs;
    lastSeq = (lastSeq + 1) & 0x0fff;
    if (lastSeq === 0) {
      now += 1;
    }
  } else {
    lastSeq = ((bytes[6] & 0x0f) << 8) | bytes[7];
  }
  lastMs = now;

  // 48-bit big-endian Unix timestamp in milliseconds
  bytes[0] = Math.floor(now / 0x10000000000) & 0xff;
  bytes[1] = Math.floor(now / 0x100000000) & 0xff;
  bytes[2] = (now >>> 24) & 0xff;
  bytes[3] = (now >>> 16) & 0xff;
  bytes[4] = (now >>> 8) & 0xff;
  bytes[5] = now & 0xff;

  // Version 7 (0111) + 12-bit monotonic sequence
  bytes[6] = 0x70 | ((lastSeq >>> 8) & 0x0f);
  bytes[7] = lastSeq & 0xff;

  // Variant 10xx
  bytes[8] = (bytes[8] & 0x3f) | 0x80;

  return formatUuid(bytes);
}

function fillRandomBytes(bytes: Uint8Array): void {
  if (typeof globalThis.crypto?.getRandomValues === "function") {
    globalThis.crypto.getRandomValues(bytes);
    return;
  }
  for (let i = 0; i < bytes.length; i += 1) {
    bytes[i] = Math.floor(Math.random() * 256);
  }
}

function formatUuid(b: Uint8Array): string {
  const hex: string[] = [];
  for (let i = 0; i < 16; i += 1) {
    hex.push(b[i].toString(16).padStart(2, "0"));
  }
  return (
    hex.slice(0, 4).join("") +
    "-" +
    hex.slice(4, 6).join("") +
    "-" +
    hex.slice(6, 8).join("") +
    "-" +
    hex.slice(8, 10).join("") +
    "-" +
    hex.slice(10, 16).join("")
  );
}
