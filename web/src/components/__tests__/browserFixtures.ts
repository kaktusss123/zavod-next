export function setDesktopPointer(): void {
  window.matchMedia = ((query: string) => ({
    matches: query.includes("fine") || query.includes("hover: hover"),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
}

export function stubNavigatorPlatform(platform: string, userAgent: string): () => void {
  const origPlatform = Object.getOwnPropertyDescriptor(Navigator.prototype, "platform");
  const origUA = Object.getOwnPropertyDescriptor(Navigator.prototype, "userAgent");
  Object.defineProperty(Navigator.prototype, "platform", {
    configurable: true,
    get: () => platform,
  });
  Object.defineProperty(Navigator.prototype, "userAgent", {
    configurable: true,
    get: () => userAgent,
  });
  return () => {
    if (origPlatform) Object.defineProperty(Navigator.prototype, "platform", origPlatform);
    if (origUA) Object.defineProperty(Navigator.prototype, "userAgent", origUA);
  };
}
