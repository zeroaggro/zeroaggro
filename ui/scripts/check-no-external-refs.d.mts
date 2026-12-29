export interface ExternalRef {
  file: string;
  line: number;
  kind: string;
  url: string;
}

export function findExternalRefs(file: string, text: string): ExternalRef[];
export function checkDir(dir: string): { files: number; refs: ExternalRef[] };
