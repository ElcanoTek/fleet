import { errorMessage } from "@/app/shared/lib/errorMessage";
import { MemoriesApiError } from "@/app/shared/lib/memoriesApi";
import { sendToSignIn } from "@/app/shared/lib/sessionExpired";

/** What a failed memory request says; an expired session goes to sign-in. */
export function memoryRequestError(err: unknown, fallback: string): string {
  if (err instanceof MemoriesApiError && err.status === 401) return sendToSignIn();
  return errorMessage(err, fallback);
}
