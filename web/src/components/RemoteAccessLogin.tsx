import { type FormEvent, useState } from 'react'
import { LockKeyhole, LogIn } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { loginRemoteAccess, remoteAccessQuery } from '@/features/remote-access/api'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'

export function RemoteAccessLogin({ initialError, mode = 'page' }: { initialError?: string; mode?: 'page' | 'dialog' }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState(initialError ?? '')
  const formId = mode === 'dialog' ? 'remote-access-reauth' : 'remote-access-login'

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    setSubmitting(true)
    setError('')
    try {
      const status = await loginRemoteAccess(username.trim(), password)
      setPassword('')
      queryClient.setQueryData(remoteAccessQuery.queryKey, status)
    } catch (e) {
      console.warn('[remote-access] Login failed', e)
      setError((e as Error).message || t('remoteAccess.loginFailed'))
    } finally {
      setSubmitting(false)
    }
  }

  const fields = (
    <form id={formId} onSubmit={submit}>
      <FieldGroup>
        <Field>
          <FieldLabel htmlFor={`${formId}-username`}>{t('remoteAccess.username')}</FieldLabel>
          <Input id={`${formId}-username`} name="username" autoFocus value={username} onChange={event => setUsername(event.target.value)} autoComplete="username" required disabled={submitting} />
        </Field>
        <Field>
          <FieldLabel htmlFor={`${formId}-password`}>{t('remoteAccess.password')}</FieldLabel>
          <Input id={`${formId}-password`} name="password" value={password} onChange={event => setPassword(event.target.value)} type="password" autoComplete="current-password" required disabled={submitting} />
          <FieldDescription>{t('remoteAccess.rememberHint')}</FieldDescription>
        </Field>
        {error && <FieldError>{error}</FieldError>}
      </FieldGroup>
    </form>
  )

  const submitButton = (
    <Button className="w-full" form={formId} type="submit" disabled={submitting || !username.trim() || !password}>
      <LogIn data-icon="inline-start" />
      {submitting ? t('remoteAccess.signingIn') : t('remoteAccess.signIn')}
    </Button>
  )

  if (mode === 'dialog') {
    return (
      <Dialog open modal>
        <DialogContent
          showCloseButton={false}
          className="max-w-sm"
          onEscapeKeyDown={event => event.preventDefault()}
          onPointerDownOutside={event => event.preventDefault()}
          onInteractOutside={event => event.preventDefault()}
        >
          <DialogHeader>
            <LockKeyhole className="mb-1 size-5" aria-hidden="true" />
            <DialogTitle>{t('remoteAccess.title')}</DialogTitle>
            <DialogDescription>{t('remoteAccess.reauthDescription')}</DialogDescription>
          </DialogHeader>
          {fields}
          <DialogFooter>{submitButton}</DialogFooter>
        </DialogContent>
      </Dialog>
    )
  }

  return (
    <main data-nova-app-shell="true" className="flex min-h-dvh items-center justify-center bg-background p-4 text-foreground">
      <Card className="w-full max-w-sm">
        <CardHeader>
          <LockKeyhole className="mb-2 size-6" aria-hidden="true" />
          <CardTitle><h1>{t('remoteAccess.title')}</h1></CardTitle>
          <CardDescription>{t('remoteAccess.description')}</CardDescription>
        </CardHeader>
        <CardContent>{fields}</CardContent>
        <CardFooter>{submitButton}</CardFooter>
      </Card>
    </main>
  )
}
