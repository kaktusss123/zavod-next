import type { FileContent } from "../../../gen/client.js";
import type { LineResolution } from "../../../lib/diffFiles.js";

export interface FileViewerPreviewTestState {
  open: boolean;
  file: FileContent | null;
  requestedPath: string;
  preferCode: boolean;
  lineResolution: LineResolution | null;
}

export function createFileViewerPreviewState(
  initial: FileViewerPreviewTestState,
): FileViewerPreviewTestState {
  let open = $state(initial.open);
  let file = $state<FileContent | null>(initial.file);
  let requestedPath = $state(initial.requestedPath);
  let preferCode = $state(initial.preferCode);
  let lineResolution = $state<LineResolution | null>(initial.lineResolution);

  return {
    get open() {
      return open;
    },
    set open(v: boolean) {
      open = v;
    },
    get file() {
      return file;
    },
    set file(v: FileContent | null) {
      file = v;
    },
    get requestedPath() {
      return requestedPath;
    },
    set requestedPath(v: string) {
      requestedPath = v;
    },
    get preferCode() {
      return preferCode;
    },
    set preferCode(v: boolean) {
      preferCode = v;
    },
    get lineResolution() {
      return lineResolution;
    },
    set lineResolution(v: LineResolution | null) {
      lineResolution = v;
    },
  };
}
