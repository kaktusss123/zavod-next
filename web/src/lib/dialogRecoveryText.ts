import type { Dialog } from "../gen/client.js";
import {
  formatUserInputDraftSummary,
  isAddressedQuestionDialog,
} from "./dialogAnswers.js";
import {
  extractUserInputQuestions,
  hasSecretUserInputQuestion,
  isUserInputSecretBlocked,
  resolveUserInputQuestionValue,
  type UserInputDraftValue,
  type UserInputQuestion,
} from "./dialogs.js";

export interface DialogEditDraft {
  readonly userInputDraft?: Record<string, UserInputDraftValue>;
  readonly userInputQuestions?: readonly UserInputQuestion[];
  readonly rawText?: string;
  readonly rawMode?: boolean;
}

interface DraftRecoveryParts {
  readonly primaryForm: string;
  readonly extraOther: string;
  readonly raw: string;
}

interface RecoverySection {
  readonly label: string;
  readonly text: string;
}

function extractHiddenOtherText(
  questions: readonly UserInputQuestion[],
  draft: Record<string, UserInputDraftValue>,
): string {
  const parts: string[] = [];
  for (const q of questions) {
    if (!q.isOther || q.options.length === 0) continue;
    const entry = draft[q.id];
    if (!entry || entry.useOther) continue;
    const other = entry.otherText?.trim() ?? "";
    if (!other) continue;
    const resolved = resolveUserInputQuestionValue(q, entry).trim();
    if (other === resolved) continue;
    parts.push(
      questions.length === 1 ? other : `${q.header ?? q.question}: ${other}`,
    );
  }
  return parts.join("\n");
}

function extractDraftParts(
  edit: DialogEditDraft | undefined,
  dialog?: Dialog,
): DraftRecoveryParts {
  if (!edit) return { primaryForm: "", extraOther: "", raw: "" };
  const raw = edit.rawText?.trim() ?? "";
  const draft = edit.userInputDraft;
  if (!draft) return { primaryForm: "", extraOther: "", raw };

  const questions =
    edit.userInputQuestions ??
    (dialog && isAddressedQuestionDialog(dialog)
      ? extractUserInputQuestions(dialog)
      : undefined);
  if (!questions || questions.length === 0) {
    return { primaryForm: "", extraOther: "", raw };
  }
  if (hasSecretUserInputQuestion(questions)) {
    return { primaryForm: "", extraOther: "", raw: "" };
  }
  return {
    primaryForm: formatUserInputDraftSummary(questions, draft),
    extraOther: extractHiddenOtherText(questions, draft),
    raw,
  };
}

export function buildRecoveryCopyText(
  sentSummary: string | null | undefined,
  edit: DialogEditDraft | undefined,
  options?: {
    readonly dialog?: Dialog;
    readonly isSecret?: boolean;
  },
): string | null {
  const dialog = options?.dialog;
  if (options?.isSecret || (dialog && isUserInputSecretBlocked(dialog))) {
    return null;
  }
  const sent = sentSummary?.trim() ?? "";
  const { primaryForm, extraOther, raw } = extractDraftParts(edit, dialog);

  const draftCandidates: readonly RecoverySection[] = edit?.rawMode
    ? [
        { label: "JSON", text: raw },
        { label: "Форма", text: primaryForm },
        { label: "Свой ответ", text: extraOther },
      ]
    : [
        { label: "Форма", text: primaryForm },
        { label: "Свой ответ", text: extraOther },
        { label: "JSON", text: raw },
      ];

  const sentLabel =
    sent === raw ? "JSON" : sent === primaryForm ? "Форма" : "Ответ";
  const candidates: readonly RecoverySection[] = sent
    ? [{ label: sentLabel, text: sent }, ...draftCandidates]
    : draftCandidates;

  const seen = new Set<string>();
  const sections: RecoverySection[] = [];
  for (const item of candidates) {
    if (!item.text || seen.has(item.text)) continue;
    seen.add(item.text);
    sections.push(item);
  }

  if (sections.length === 0) return null;
  if (sections.length === 1) return sections[0].text;
  return sections.map((s) => `${s.label}:\n${s.text}`).join("\n\n");
}

export function extractUnsentText(
  dialog: Dialog,
  edit: DialogEditDraft | undefined,
): string | null {
  return buildRecoveryCopyText(null, edit, { dialog });
}
