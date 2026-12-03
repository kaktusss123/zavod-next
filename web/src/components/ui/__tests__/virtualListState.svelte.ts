export interface TestTurnItem {
  id: string;
  label: string;
}

export function createVirtualListTestState(
  initial: TestTurnItem[],
  initialOverscan = 5,
) {
  let items = $state<TestTurnItem[]>(initial);
  let overscan = $state<number>(initialOverscan);
  return {
    get items() {
      return items;
    },
    set items(next: TestTurnItem[]) {
      items = next;
    },
    get overscan() {
      return overscan;
    },
    set overscan(next: number) {
      overscan = next;
    },
  };
}
