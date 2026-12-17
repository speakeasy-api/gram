import { ErrorAlert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { Checkbox } from "@/components/ui/Checkbox";
import { Dialog } from "@/components/ui/Dialog";
import { Input } from "@/components/moon/input";
import { Textarea } from "@/components/moon/textarea";
import { Text } from "@/components/ui/Text";
import { useQueryState } from "nuqs";
import type { ApproveSkillSuggestionResultOutcome } from "@gram/client/models/components/approveskillsuggestionresult.js";
import type { RecordSkillResult } from "@gram/client/models/components/recordskillresult.js";
import type { SkillEditSuggestionChange } from "@gram/client/models/components/skilleditsuggestionchange.js";
import type { SkillFile } from "@gram/client/models/components/skillfile.js";
import type { SkillFileInput } from "@gram/client/models/components/skillfileinput.js";
import { useGramContext } from "@gram/client/react-query/_context.js";
import { buildSkillVersionFileQuery } from "@gram/client/react-query/skillVersionFile.core.js";
import { useApproveSkillSuggestionMutation } from "@gram/client/react-query/approveSkillSuggestion.js";
import { useCreateSkillMutation } from "@gram/client/react-query/createSkill.js";
import { useCreateSkillChangeRequestMutation } from "@gram/client/react-query/createSkillChangeRequest.js";
import { buildSkillChangeRequestFileQuery } from "@gram/client/react-query/skillChangeRequestFile.core.js";
import { useUpdateSkillChangeRequestMutation } from "@gram/client/react-query/updateSkillChangeRequest.js";
import { useQueryClient } from "@tanstack/react-query";
import { X } from "lucide-react";
import { useId, useRef, useState } from "react";
import { toast } from "sonner";
import {
  decodeManifestFile,
  manifestByteLength,
  MAX_SKILL_MANIFEST_BYTES,
  SKILL_MANIFEST_TEMPLATE,
  validateManifestContent,
} from "./skill-manifest";
import { invalidateSkillQueries } from "./invalidate-skill-queries";
import {
  type DraftSkillFile,
  formatFileSize,
  type SkillUploadEntry,
  isSkillScript,
  loadUploadedFileContents,
  parseSkillUpload,
  readSkillFolder,
  readSkillZipFile,
  rootNameWarning,
  SkillUploadError,
  validateSkillFiles,
} from "./skill-files";
import { SkillValidationErrors } from "./SkillValidationErrors";

export type SkillManifestDialogMode =
  | "create"
  | "propose"
  | "edit-proposal"
  | "approve-suggestion";

/** The server's limits on a change request's title and description. */
const MAX_PROPOSAL_TITLE_LENGTH = 200;
const MAX_PROPOSAL_DESCRIPTION_LENGTH = 4000;

const MODE_COPY: Record<
  SkillManifestDialogMode,
  { title: string; description: string; submit: string }
> = {
  create: {
    title: "Add skill",
    description:
      "Paste a SKILL.md manifest, or upload a skill folder or .zip to include its scripts, references, and assets.",
    submit: "Add skill",
  },
  propose: {
    title: "Propose a change",
    description:
      "Edit SKILL.md or its supporting files. Nothing changes for agents until someone merges your change on the Change Requests tab.",
    submit: "Propose change",
  },
  "edit-proposal": {
    title: "Edit proposed change",
    description:
      "Change what this proposal contains. Nothing changes for agents until someone merges it.",
    submit: "Save change",
  },
  "approve-suggestion": {
    title: "Edit and approve suggestion",
    description:
      "Review the complete proposed SKILL.md. Approval records a new version unless the skill changed, in which case the suggestion is superseded.",
    submit: "Approve edited suggestion",
  },
};

export function SkillManifestDialog({
  mode,
  open,
  onOpenChange,
  skillId,
  derivedFromVersionId,
  suggestionId,
  onSuggestionApproved,
  changeRequest,
  initialContent = "",
  existingFiles = [],
  supportingFileChanges = [],
  suggestionBaseVersionId,
}: {
  mode: SkillManifestDialogMode;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  skillId?: string;
  derivedFromVersionId?: string;
  suggestionId?: string;
  onSuggestionApproved?: (outcome: ApproveSkillSuggestionResultOutcome) => void;
  /** The change request being edited, in edit-proposal mode. */
  changeRequest?: {
    id: string;
    title: string;
    description?: string;
    /** The revision the editor opened, which a save must still match. */
    revision: number;
    /** True when the skill has moved past the version it was written against. */
    outOfDate?: boolean;
  };
  initialContent?: string;
  /** Supporting files of the version being edited, kept unless the user changes them. */
  existingFiles?: SkillFile[];
  /**
   * The suggestion's proposed changes to files other than SKILL.md. An edited
   * approval replaces SKILL.md only, so the reviewer picks which of these to
   * keep, and exactly those are sent with the approval.
   */
  supportingFileChanges?: SkillEditSuggestionChange[];
  /**
   * The version the suggestion was based on when the editor opened. Sent with
   * the approval so a draft opened before another reviewer approved part of
   * the suggestion, which rebases it, is refused instead of replacing the
   * newer SKILL.md.
   */
  suggestionBaseVersionId?: string;
}): JSX.Element {
  const copy = MODE_COPY[mode];
  const [, setSelectedSkillId] = useQueryState("skill");
  const queryClient = useQueryClient();
  const client = useGramContext();
  // An edited approval does not upload files: the version keeps the base
  // files, with whichever suggested file changes the reviewer keeps.
  const managesFiles = mode !== "approve-suggestion";
  // A proposal is saved as a change request, not as a version.
  const proposes = mode === "propose" || mode === "edit-proposal";
  const [proposalTitle, setProposalTitle] = useState(
    changeRequest?.title ?? "",
  );
  const [proposalDescription, setProposalDescription] = useState(
    changeRequest?.description ?? "",
  );
  const [proposalError, setProposalError] = useState<string | null>(null);
  // An out-of-date proposal stays written against its old base unless its
  // editor says it now holds the current version's edits.
  const [markCurrent, setMarkCurrent] = useState(false);
  // The revision the editor opened with. A refetch can replace the prop while
  // the draft on screen is still the one that was opened, so a save names
  // this one and the server refuses it if someone saved in between.
  const [openedRevision, setOpenedRevision] = useState(changeRequest?.revision);
  const offersMarkCurrent =
    mode === "edit-proposal" && changeRequest?.outOfDate === true;
  const initialDraftFiles = (): DraftSkillFile[] =>
    existingFiles.map((file) => ({
      kind: "existing",
      path: file.path,
      sizeBytes: file.sizeBytes,
      contentType: file.contentType,
    }));
  const fieldId = useId();
  const helpId = `${fieldId}-help`;
  const errorId = `${fieldId}-error`;
  const [content, setContent] = useState(initialContent);
  // The editor stays bound to the file changes the reviewer saw when it
  // opened. If the suggestion is regenerated while it is open, approval
  // sends those IDs and the server refuses the stale ones, rather than this
  // quietly matching nothing in the new rows and sending an empty list.
  const [reviewedFileChanges] = useState(supportingFileChanges);
  const [reviewedBaseVersionId] = useState(suggestionBaseVersionId);
  const [keptFileChanges, setKeptFileChanges] = useState<ReadonlySet<string>>(
    () => new Set(reviewedFileChanges.map((change) => change.id)),
  );
  const [fieldError, setFieldError] = useState<string | null>(null);
  const [mutationError, setMutationError] = useState<string | null>(null);
  const [reconcilingApproval, setReconcilingApproval] = useState(false);
  const [approvalUncertain, setApprovalUncertain] = useState(false);
  const [savedResult, setSavedResult] = useState<RecordSkillResult | null>(
    null,
  );
  const [continuing, setContinuing] = useState(false);
  const [persistedSkillId, setPersistedSkillId] = useState<string | null>(null);
  // The version that seeded the draft's kept files. Pinned so their bytes are
  // read from that version even if a newer one arrives while editing.
  const [baseVersionId, setBaseVersionId] = useState(derivedFromVersionId);
  // Covers reading file bytes before the save request starts, so the dialog
  // cannot be cancelled or submitted twice while a save is being prepared.
  const [preparingSave, setPreparingSave] = useState(false);
  const submitting = useRef(false);
  const [noOpContent, setNoOpContent] = useState<string | null>(null);
  const [readingFile, setReadingFile] = useState(false);
  const fileReadSeq = useRef(0);
  const [draftFiles, setDraftFiles] =
    useState<DraftSkillFile[]>(initialDraftFiles);
  // Files are sent only when the user changed the set; otherwise the new
  // version keeps the base version's files on the server.
  const [filesRevision, setFilesRevision] = useState(0);
  const [uploadRootDir, setUploadRootDir] = useState<string | null>(null);
  const [filesErrors, setFilesErrors] = useState<string[]>([]);
  // A folder or zip that could not be read. Saving stays blocked until the
  // user uploads again or dismisses it, so the previous draft is never saved
  // by mistake in its place.
  const [uploadError, setUploadError] = useState<string | null>(null);
  const [noOpFilesRevision, setNoOpFilesRevision] = useState<number | null>(
    null,
  );
  const createMutation = useCreateSkillMutation();
  const approveSuggestionMutation = useApproveSkillSuggestionMutation();
  const createChangeRequestMutation = useCreateSkillChangeRequestMutation();
  const updateChangeRequestMutation = useUpdateSkillChangeRequestMutation();
  const isPending =
    createChangeRequestMutation.isPending ||
    updateChangeRequestMutation.isPending ||
    createMutation.isPending ||
    approveSuggestionMutation.isPending;
  const isBusy = isPending || reconcilingApproval || preparingSave;
  // A folder, .zip or SKILL.md being read replaces the draft when it lands,
  // so the draft cannot be edited until then. The upload pickers stay
  // enabled: a newer pick replaces the read in flight.
  const draftLocked = isBusy || readingFile;
  const savedInvalid = savedResult?.version.specValid === false;
  const noChanges = savedResult?.createdVersion === false;
  const unchangedNoOp =
    noOpContent === content && noOpFilesRevision === filesRevision;
  const filesChanged = filesRevision > 0;
  const nameWarning = rootNameWarning(content, uploadRootDir);
  const submitLabel = persistedSkillId ? "Propose fix" : copy.submit;

  const reset = (): void => {
    setContent(initialContent);
    setProposalTitle(changeRequest?.title ?? "");
    setProposalDescription(changeRequest?.description ?? "");
    setProposalError(null);
    setMarkCurrent(false);
    setOpenedRevision(changeRequest?.revision);
    setFieldError(null);
    setMutationError(null);
    setReconcilingApproval(false);
    setApprovalUncertain(false);
    setSavedResult(null);
    setContinuing(false);
    setPersistedSkillId(null);
    setBaseVersionId(derivedFromVersionId);
    setNoOpContent(null);
    setNoOpFilesRevision(null);
    setDraftFiles(initialDraftFiles());
    setFilesRevision(0);
    setUploadRootDir(null);
    setFilesErrors([]);
    setUploadError(null);
    fileReadSeq.current += 1;
    setReadingFile(false);
    createMutation.reset();
    approveSuggestionMutation.reset();
  };

  const handleOpenChange = (nextOpen: boolean): void => {
    if (!nextOpen && isBusy) return;
    if (!nextOpen) reset();
    onOpenChange(nextOpen);
  };

  const resolveFileInputs = async (): Promise<SkillFileInput[] | undefined> => {
    if (!managesFiles || !filesChanged) return undefined;
    // Add skill has no skillId prop; once a save lands on a skill, its kept
    // files are read from the skill that save returned.
    const fileSkillId = persistedSkillId ?? skillId;
    // Uploaded files left unread (the upload was over the limits before
    // files were removed) are read now, together, so the entries of a
    // trimmed .zip share one pass over the archive.
    const uploaded = await loadUploadedFileContents(draftFiles);
    return Promise.all(
      draftFiles.map(async (file): Promise<SkillFileInput> => {
        if (file.kind === "new") {
          const content = uploaded.get(file.path);
          if (!content) throw new Error(`Unable to read ${file.path}.`);
          return { path: file.path, content };
        }
        // A kept file's bytes live on the server; fetch them so the request
        // can carry the complete new set. A proposal being edited holds its
        // own copy of every file.
        if (mode === "edit-proposal") {
          if (!skillId || !changeRequest) {
            throw new Error(`Unable to keep ${file.path}.`);
          }
          const proposed = await queryClient.fetchQuery(
            buildSkillChangeRequestFileQuery(client, {
              skillId,
              changeRequestId: changeRequest.id,
              path: file.path,
            }),
          );
          return {
            path: file.path,
            content: proposed.content,
            contentType: file.contentType,
          };
        }
        if (!fileSkillId || !baseVersionId) {
          throw new Error(`Unable to keep ${file.path}.`);
        }
        const stored = await queryClient.fetchQuery({
          ...buildSkillVersionFileQuery(client, {
            skillId: fileSkillId,
            versionId: baseVersionId,
            path: file.path,
          }),
          staleTime: Infinity,
        });
        return {
          path: file.path,
          content: stored.content,
          contentType: file.contentType,
        };
      }),
    );
  };

  const submit = async (): Promise<void> => {
    if (uploadError || submitting.current) return;
    submitting.current = true;
    setPreparingSave(true);
    try {
      await save();
    } finally {
      submitting.current = false;
      setPreparingSave(false);
    }
  };

  const save = async (): Promise<void> => {
    const validationError = validateManifestContent(content);
    setFieldError(validationError);
    setMutationError(null);
    // Files are validated only when this save replaces the set; a
    // manifest-only save sends none, so the stored set cannot block it.
    const fileErrors =
      managesFiles && filesChanged ? validateSkillFiles(draftFiles) : [];
    setFilesErrors(fileErrors);
    const title = proposalTitle.trim();
    const titleError =
      proposes && !title ? "Give the change a short title." : null;
    setProposalError(titleError);
    if (validationError || fileErrors.length > 0 || titleError) return;

    try {
      if (mode === "approve-suggestion") {
        if (!suggestionId) {
          setMutationError("A suggestion ID is required to approve this edit.");
          return;
        }
        let approval:
          | Awaited<ReturnType<typeof approveSuggestionMutation.mutateAsync>>
          | undefined;
        setReconcilingApproval(true);
        try {
          approval = await approveSuggestionMutation.mutateAsync({
            request: {
              approveSkillSuggestionRequestBody: {
                id: suggestionId,
                content,
                ...(reviewedBaseVersionId && {
                  expectedBaseVersionId: reviewedBaseVersionId,
                }),
                // Sent whenever the suggestion changes other files, even when
                // none are kept: an omitted list is refused, so a change the
                // reviewer never saw cannot be applied.
                ...(reviewedFileChanges.length > 0 && {
                  changeIds: reviewedFileChanges
                    .filter((change) => keptFileChanges.has(change.id))
                    .map((change) => change.id),
                }),
              },
            },
          });
        } catch (error) {
          const message =
            error instanceof Error
              ? error.message
              : "Unable to approve suggestion.";
          setMutationError(
            `${message} Approval status may be unknown. Review the refreshed state before retrying.`,
          );
          setApprovalUncertain(true);
        } finally {
          await invalidateSkillQueries(queryClient).catch(() => undefined);
          setReconcilingApproval(false);
        }
        if (!approval) return;
        onSuggestionApproved?.(approval.outcome);
        handleOpenChange(false);
        switch (approval.outcome) {
          case "applied":
            toast.success("Suggested edit approved");
            break;
          case "partially_applied":
            // File changes the reviewer did not keep stay proposed.
            toast.success(
              "Edit approved. The file changes you left out are still suggested.",
            );
            break;
          case "superseded":
            toast.info("Suggestion was superseded because the skill changed");
        }
        return;
      }

      if (proposes) {
        if (!skillId) {
          setMutationError("A skill ID is required to propose a change.");
          return;
        }
        const proposal = {
          id: skillId,
          title,
          description: proposalDescription.trim() || undefined,
          content,
          files: await resolveFileInputs(),
        };
        if (mode === "edit-proposal") {
          if (!changeRequest || openedRevision === undefined) {
            setMutationError("A change request is required to save this.");
            return;
          }
          await updateChangeRequestMutation.mutateAsync({
            request: {
              updateSkillChangeRequestRequestBody: {
                ...proposal,
                changeRequestId: changeRequest.id,
                revision: openedRevision,
                // Without it the draft keeps its base, so a stale draft stays
                // out of date and cannot be merged over newer edits.
                baseVersionId:
                  offersMarkCurrent && markCurrent ? baseVersionId : undefined,
              },
            },
          });
          toast.success("Change saved");
        } else {
          await createChangeRequestMutation.mutateAsync({
            request: {
              // The version the draft was written against. The server
              // refuses it once the skill has moved past that version.
              createSkillChangeRequestRequestBody: {
                ...proposal,
                baseVersionId,
              },
            },
          });
          toast.success(
            "Change proposed. Review it on the Change Requests tab.",
          );
        }
        await invalidateSkillQueries(queryClient);
        handleOpenChange(false);
        return;
      }

      const files = await resolveFileInputs();
      if (persistedSkillId) {
        // The skill already exists, so a further edit is proposed like any
        // other change to it.
        await createChangeRequestMutation.mutateAsync({
          request: {
            createSkillChangeRequestRequestBody: {
              id: persistedSkillId,
              title: "Fix SKILL.md",
              content,
              files,
            },
          },
        });
        toast.success("Change proposed. Review it on the Change Requests tab.");
        await invalidateSkillQueries(queryClient);
        handleOpenChange(false);
        void setSelectedSkillId(persistedSkillId);
        return;
      }
      const result: RecordSkillResult = await createMutation.mutateAsync({
        request: { createSkillRequestBody: { content, files } },
      });

      if (!result.createdVersion) {
        setPersistedSkillId(result.skill.id);
        setNoOpContent(content);
        setNoOpFilesRevision(filesRevision);
        setSavedResult(result);
        return;
      }

      await invalidateSkillQueries(queryClient);
      if (!result.version.specValid) {
        setPersistedSkillId(result.skill.id);
        setNoOpContent(null);
        setSavedResult(result);
        return;
      }

      handleOpenChange(false);
      void setSelectedSkillId(result.skill.id);
    } catch (error) {
      setMutationError(
        error instanceof Error ? error.message : "Unable to save SKILL.md.",
      );
    }
  };

  // A SKILL.md that cannot be read leaves the draft as it was, so the failure
  // is reported as a dismissible upload error rather than a problem with the
  // draft: dismissing it keeps the current draft savable.
  const handleFile = async (file: File | undefined): Promise<void> => {
    if (!file) return;
    // Every pick replaces a read still in flight, even one refused for its
    // size. Otherwise an older bundle could finish afterwards, clear this
    // error, and replace the draft.
    const seq = ++fileReadSeq.current;
    if (file.size > MAX_SKILL_MANIFEST_BYTES) {
      setReadingFile(false);
      setUploadError(
        `SKILL.md must be 65,536 bytes or fewer (currently ${file.size.toLocaleString()} bytes).`,
      );
      return;
    }
    setReadingFile(true);
    try {
      const nextContent = decodeManifestFile(await file.arrayBuffer());
      if (seq !== fileReadSeq.current) return;
      setUploadError(null);
      setContent(nextContent);
      setSavedResult(null);
      setContinuing(false);
      setFieldError(validateManifestContent(nextContent));
    } catch {
      if (seq !== fileReadSeq.current) return;
      setUploadError("The selected file is not valid UTF-8.");
    } finally {
      if (seq === fileReadSeq.current) setReadingFile(false);
    }
  };

  const handleSkillUpload = async (
    read: () => Promise<SkillUploadEntry[]> | SkillUploadEntry[],
  ): Promise<void> => {
    const seq = ++fileReadSeq.current;
    setReadingFile(true);
    try {
      const parsed = parseSkillUpload(await read());
      if (seq !== fileReadSeq.current) return;
      setUploadError(null);
      setContent(parsed.manifest);
      setDraftFiles(parsed.files);
      setFilesRevision((revision) => revision + 1);
      setUploadRootDir(parsed.rootDir);
      setSavedResult(null);
      setContinuing(false);
      setFieldError(validateManifestContent(parsed.manifest));
      setFilesErrors(validateSkillFiles(parsed.files));
    } catch (error) {
      if (seq !== fileReadSeq.current) return;
      setUploadError(
        error instanceof SkillUploadError
          ? error.message
          : "Unable to read the selected files.",
      );
    } finally {
      if (seq === fileReadSeq.current) setReadingFile(false);
    }
  };

  const removeFile = (path: string): void => {
    const next = draftFiles.filter((file) => file.path !== path);
    setDraftFiles(next);
    setFilesRevision((revision) => revision + 1);
    setSavedResult(null);
    setFilesErrors((errors) =>
      errors.length > 0 ? validateSkillFiles(next) : errors,
    );
  };

  const insertTemplate = (): void => {
    setContent(SKILL_MANIFEST_TEMPLATE);
    setFieldError(null);
    if (!approvalUncertain) setMutationError(null);
    setSavedResult(null);
  };

  const continueEditing = (): void => {
    setSavedResult(null);
    setContinuing(true);
  };

  const viewSkill = (): void => {
    if (!savedResult) return;
    handleOpenChange(false);
    void setSelectedSkillId(savedResult.skill.id);
  };

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <Dialog.Content className="max-h-[calc(100vh-2rem)] grid-rows-[auto_minmax(0,1fr)_auto] sm:max-w-3xl">
        <Dialog.Header>
          <Dialog.Title>{copy.title}</Dialog.Title>
          <Dialog.Description>{copy.description}</Dialog.Description>
        </Dialog.Header>

        <div className="min-h-0 space-y-4 overflow-y-auto pr-1">
          <SavedManifestResult
            result={savedResult}
            noChanges={noChanges}
            onContinue={continueEditing}
            onView={viewSkill}
          />

          {continuing && (
            <Text small muted role="status">
              This skill is saved. A further save proposes your edit as a change
              request on it. Change the manifest before saving again.
            </Text>
          )}

          {proposes && (
            <div className="space-y-3">
              <div className="space-y-2">
                <label
                  htmlFor={`${fieldId}-title`}
                  className="text-sm font-medium"
                >
                  Title
                </label>
                <Input
                  id={`${fieldId}-title`}
                  value={proposalTitle}
                  maxLength={MAX_PROPOSAL_TITLE_LENGTH}
                  disabled={isBusy}
                  placeholder="What does this change do?"
                  aria-invalid={proposalError !== null}
                  onChange={(event) => {
                    setProposalTitle(event.target.value);
                    setProposalError(null);
                  }}
                />
                {proposalError && (
                  <Text small role="alert" className="text-destructive">
                    {proposalError}
                  </Text>
                )}
              </div>
              <div className="space-y-2">
                <label
                  htmlFor={`${fieldId}-description`}
                  className="text-sm font-medium"
                >
                  Description (optional)
                </label>
                <Textarea
                  id={`${fieldId}-description`}
                  value={proposalDescription}
                  rows={2}
                  maxLength={MAX_PROPOSAL_DESCRIPTION_LENGTH}
                  disabled={isBusy}
                  placeholder="Why is it needed?"
                  onChange={(event) =>
                    setProposalDescription(event.target.value)
                  }
                />
              </div>
              {offersMarkCurrent && (
                <label className="flex items-start gap-2 text-sm">
                  <Checkbox
                    className="mt-0.5"
                    checked={markCurrent}
                    disabled={isBusy}
                    onCheckedChange={(checked) =>
                      setMarkCurrent(checked === true)
                    }
                  />
                  <span className="space-y-1">
                    <span className="block font-medium">
                      Mark as written against the current version
                    </span>
                    <Text as="span" small muted className="block">
                      The skill changed after this was proposed. Merging
                      replaces the current version with this proposal, so check
                      that it keeps the newer edits first.
                    </Text>
                  </span>
                </label>
              )}
            </div>
          )}

          <div className="space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <label htmlFor={fieldId} className="text-sm font-medium">
                SKILL.md content
              </label>
              <div className="flex flex-wrap items-center gap-3">
                {mode === "create" && (
                  <Button
                    type="button"
                    variant="tertiary"
                    size="xs"
                    className="h-auto p-0"
                    disabled={draftLocked || savedInvalid}
                    onClick={insertTemplate}
                  >
                    Insert template
                  </Button>
                )}
                <label className="text-primary cursor-pointer text-sm font-medium hover:underline">
                  Upload SKILL.md
                  <input
                    type="file"
                    accept=".md,text/markdown,text/plain"
                    className="sr-only"
                    disabled={isBusy || savedInvalid}
                    onChange={(event) => {
                      void handleFile(event.currentTarget.files?.[0]);
                      event.currentTarget.value = "";
                    }}
                  />
                </label>
                {managesFiles && (
                  <>
                    <label className="text-primary cursor-pointer text-sm font-medium hover:underline">
                      Upload folder
                      <input
                        type="file"
                        multiple
                        className="sr-only"
                        aria-label="Upload skill folder"
                        disabled={isBusy || savedInvalid}
                        {...{ webkitdirectory: "" }}
                        onChange={(event) => {
                          const picked = Array.from(
                            event.currentTarget.files ?? [],
                          );
                          if (picked.length > 0) {
                            void handleSkillUpload(() =>
                              readSkillFolder(picked),
                            );
                          }
                          event.currentTarget.value = "";
                        }}
                      />
                    </label>
                    <label className="text-primary cursor-pointer text-sm font-medium hover:underline">
                      Upload .zip
                      <input
                        type="file"
                        accept=".zip,application/zip"
                        className="sr-only"
                        aria-label="Upload skill .zip"
                        disabled={isBusy || savedInvalid}
                        onChange={(event) => {
                          const zip = event.currentTarget.files?.[0];
                          if (zip) {
                            void handleSkillUpload(() => readSkillZipFile(zip));
                          }
                          event.currentTarget.value = "";
                        }}
                      />
                    </label>
                  </>
                )}
              </div>
            </div>
            <Textarea
              id={fieldId}
              value={content}
              rows={18}
              disabled={draftLocked || savedInvalid}
              className="min-h-64 resize-y font-mono text-sm"
              aria-invalid={fieldError !== null}
              aria-describedby={`${helpId}${fieldError ? ` ${errorId}` : ""}`}
              onChange={(event) => {
                setContent(event.currentTarget.value);
                setFieldError(null);
                if (!approvalUncertain) setMutationError(null);
                setSavedResult(null);
              }}
            />
            <div className="flex flex-wrap justify-between gap-2">
              <Text id={helpId} small muted>
                UTF-8, up to 65,536 bytes.
              </Text>
              <Text small muted className="font-mono">
                {manifestByteLength(content).toLocaleString()} bytes
              </Text>
            </div>
            <div id={errorId} aria-live="polite">
              {fieldError && (
                <Text small destructive>
                  {fieldError}
                </Text>
              )}
            </div>
          </div>

          {uploadError && (
            <div
              role="alert"
              className="border-destructive/40 flex items-start justify-between gap-3 border px-3 py-2"
            >
              <Text small destructive>
                {uploadError} Upload again, or dismiss this to keep the current
                draft.
              </Text>
              <Button
                type="button"
                variant="tertiary"
                size="xs"
                className="h-auto shrink-0 p-0"
                onClick={() => setUploadError(null)}
              >
                Dismiss
              </Button>
            </div>
          )}

          {mode === "approve-suggestion" && reviewedFileChanges.length > 0 && (
            <SuggestedFileChangesField
              changes={reviewedFileChanges}
              kept={keptFileChanges}
              disabled={isBusy}
              onToggle={(changeId) =>
                setKeptFileChanges((current) => {
                  const next = new Set(current);
                  if (!next.delete(changeId)) next.add(changeId);
                  return next;
                })
              }
            />
          )}

          {managesFiles && (
            <SupportingFilesField
              files={draftFiles}
              errors={filesErrors}
              nameWarning={nameWarning}
              replacesOnUpload={proposes}
              disabled={draftLocked || savedInvalid}
              onRemove={removeFile}
            />
          )}

          {mutationError && (
            <ErrorAlert
              title={
                mode === "approve-suggestion"
                  ? "Unable to approve suggestion"
                  : "Unable to save skill"
              }
              error={mutationError}
            />
          )}
        </div>

        <Dialog.Footer>
          <Button
            variant="secondary"
            disabled={isBusy}
            onClick={() => handleOpenChange(false)}
          >
            Cancel
          </Button>
          <Button
            onClick={() => void submit()}
            disabled={
              isBusy ||
              readingFile ||
              uploadError !== null ||
              // Fix the SKILL.md or supporting-file problems shown above
              // before saving; the server would reject them anyway.
              fieldError !== null ||
              filesErrors.length > 0 ||
              savedInvalid ||
              unchangedNoOp ||
              approvalUncertain
            }
          >
            {isBusy ? "Saving..." : submitLabel}
          </Button>
        </Dialog.Footer>
      </Dialog.Content>
    </Dialog>
  );
}

/**
 * The suggestion's changes to other files, each kept or left out of an edited
 * approval. Editing SKILL.md does not touch them, so the choice is explicit.
 */
function SuggestedFileChangesField({
  changes,
  kept,
  disabled,
  onToggle,
}: {
  changes: SkillEditSuggestionChange[];
  kept: ReadonlySet<string>;
  disabled: boolean;
  onToggle: (changeId: string) => void;
}): JSX.Element {
  return (
    <section aria-label="Changes to other files" className="space-y-2">
      <div className="space-y-1">
        <span className="text-sm font-medium">Changes to other files</span>
        <Text small muted>
          {`${kept.size} of ${changes.length} kept. Kept changes are applied with your edited SKILL.md; the rest stay suggested.`}
        </Text>
      </div>
      <ul className="divide-border divide-y border">
        {changes.map((change) => {
          // Two changes to one file can share a rationale, so each option is
          // numbered within its file and shows the lines it edits.
          const sameFile = changes.filter(
            (other) => other.path === change.path,
          );
          const label =
            sameFile.length > 1
              ? `Keep change ${sameFile.indexOf(change) + 1} of ${sameFile.length} to ${change.path}`
              : `Keep the change to ${change.path}`;
          const preview = editedLines(change.proposedDiff);
          return (
            <li key={change.id} className="flex items-start gap-3 px-3 py-2">
              <Checkbox
                className="mt-0.5"
                checked={kept.has(change.id)}
                onCheckedChange={() => onToggle(change.id)}
                disabled={disabled}
                aria-label={label}
              />
              <div className="min-w-0 space-y-1">
                <Text small className="truncate font-mono" title={change.path}>
                  {sameFile.length > 1
                    ? `${change.path} · change ${sameFile.indexOf(change) + 1} of ${sameFile.length}`
                    : change.path}
                </Text>
                <Text small muted className="line-clamp-2">
                  {change.rationale}
                </Text>
                {preview.length > 0 && (
                  <pre className="border-border overflow-x-auto border px-2 py-1 font-mono text-xs">
                    {preview.join("\n")}
                  </pre>
                )}
              </div>
            </li>
          );
        })}
      </ul>
    </section>
  );
}

/**
 * The first lines a patch removes or adds, for telling changes apart. File
 * headers are skipped only in the preamble: inside a hunk, the first
 * character identifies the record, so a removed `--dry-run` reads `---dry-run`
 * and is still a removed line. Hunk header counts mark where each hunk ends.
 */
function editedLines(diff: string, limit = 4): string[] {
  const lines: string[] = [];
  let oldLeft = 0;
  let newLeft = 0;
  for (const line of diff.split("\n")) {
    if (oldLeft <= 0 && newLeft <= 0) {
      const hunk = /^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@/.exec(line);
      if (hunk) {
        oldLeft = hunk[1] === undefined ? 1 : Number(hunk[1]);
        newLeft = hunk[2] === undefined ? 1 : Number(hunk[2]);
      }
      continue;
    }
    if (line.startsWith("-")) {
      oldLeft--;
      lines.push(line);
    } else if (line.startsWith("+")) {
      newLeft--;
      lines.push(line);
    } else if (line.startsWith(" ")) {
      oldLeft--;
      newLeft--;
    }
  }
  return lines.length > limit
    ? [...lines.slice(0, limit), `… ${lines.length - limit} more`]
    : lines;
}

function SupportingFilesField({
  files,
  errors,
  nameWarning,
  replacesOnUpload,
  disabled,
  onRemove,
}: {
  files: DraftSkillFile[];
  errors: string[];
  nameWarning: string | null;
  replacesOnUpload: boolean;
  disabled: boolean;
  onRemove: (path: string) => void;
}): JSX.Element {
  const total = files.reduce((sum, file) => sum + file.sizeBytes, 0);
  return (
    <section aria-label="Supporting files" className="space-y-2">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <span className="text-sm font-medium">Supporting files</span>
        {files.length > 0 && (
          <Text small muted className="font-mono">
            {files.length} {files.length === 1 ? "file" : "files"} ·{" "}
            {formatFileSize(total)}
          </Text>
        )}
      </div>
      {files.length === 0 ? (
        <Text small muted>
          None. Upload a skill folder or .zip to add scripts, references, or
          assets.
        </Text>
      ) : (
        <ul className="divide-border max-h-56 divide-y overflow-y-auto border">
          {files.map((file) => (
            <li
              key={file.path}
              className="flex items-center gap-3 px-3 py-1.5 text-sm"
            >
              <span
                className="min-w-0 flex-1 truncate font-mono"
                title={file.path}
              >
                {file.path}
              </span>
              {isSkillScript(file.path) && (
                <Text small muted>
                  Script
                </Text>
              )}
              <Text small muted className="shrink-0 font-mono">
                {formatFileSize(file.sizeBytes)}
              </Text>
              <Button
                type="button"
                variant="tertiary"
                size="xs"
                className="h-6 w-6 shrink-0 p-0"
                disabled={disabled}
                aria-label={`Remove ${file.path}`}
                onClick={() => onRemove(file.path)}
              >
                <X className="h-3.5 w-3.5" />
              </Button>
            </li>
          ))}
        </ul>
      )}
      <Text small muted>
        {replacesOnUpload
          ? "Uploading a folder or .zip replaces SKILL.md and every supporting file. "
          : ""}
        Up to 100 files, 5 MB each and 10 MB in total.
      </Text>
      {nameWarning && (
        <Text small className="text-warning" role="status">
          {nameWarning}
        </Text>
      )}
      {errors.length > 0 && (
        <ul
          role="alert"
          aria-label="Supporting file problems"
          className="border-destructive/40 space-y-1 border px-3 py-2"
        >
          {errors.map((error) => (
            <li key={error}>
              <Text small destructive>
                {error}
              </Text>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function SavedManifestResult({
  result,
  noChanges,
  onContinue,
  onView,
}: {
  result: RecordSkillResult | null;
  noChanges: boolean;
  onContinue: () => void;
  onView: () => void;
}): JSX.Element | null {
  if (!result) return null;

  let title = "Saved with validation issues.";
  if (noChanges) title = "No changes detected.";
  return (
    <div
      className="border-border bg-muted/30 space-y-3 border p-4"
      role="status"
    >
      <Text variant="subheading">{title}</Text>
      {!noChanges && (
        <SkillValidationErrors errors={result.version.validationErrors} />
      )}
      <Text small muted>
        Continue editing keeps this saved skill selected. A further save
        proposes your edit as a change request on it.
      </Text>
      <div className="flex flex-wrap gap-2">
        <Button size="sm" onClick={onView}>
          View skill
        </Button>
        <Button size="sm" variant="secondary" onClick={onContinue}>
          Continue editing
        </Button>
      </div>
    </div>
  );
}
