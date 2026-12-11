package adapters

import (
	"context"
	"errors"
	"io/fs"
	"os"
)

// An unsuccessful missing-queue publication leaves the exact offer under its
// private name. The empty-inode algorithm never relocates a public queue.
func (d *durableQueuedMkdir) managedCleanupJob() (*os.Root, error) {
	base, err := mkdirEarlyBucket(d.r.spool, ".unraid-cli-mkdir-claims")
	if err != nil {
		return nil, err
	}
	if base != nil {
		defer base.Close()
	}
	return d.earlyChild(base, d.j.rec.ID, d.j.rec.SpoolJob, false)
}

func (d *durableQueuedMkdir) cleanManagedOffer(ctx context.Context) error {
	if err := d.managedGrant(ctx); err != nil {
		return err
	}
	j := d.j
	m := j.rec
	if m.OfferReceiptGeneration != "" {
		if _, err := d.managedReceipt(); err != nil {
			return err
		}
		// Nothing from a successfully published offer remains in the private
		// job. Leave consumer artifacts to their own state machine.
		if (m.Phase == "committed" || m.Phase == "aborted") && m.Phase == m.Outcome {
			return nil
		}
		job, err := d.spoolJob(false)
		if err != nil {
			// A retiring consumer may already have removed its entire job.
			if m.Phase == "retiring" && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		defer job.Close()
		for _, name := range []string{managedOfferFile, "empty-claim"} {
			if _, err = job.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
				return errTarget
			}
		}
		return nil
	}
	if m.Phase != "offering" && m.Phase != "revoking_offer" {
		// Before the offering transition no public queue file can have
		// been touched. Early retirement verifies the private names itself.
		if mkdirEarlyPhase(m.Phase) || (m.Phase == "aborted" && m.Outcome == "aborted") {
			return nil
		}
		return errTarget
	}
	if m.ConsumerRun != "" {
		return errTarget
	}
	if err := d.publicQueueClear(ctx); err != nil {
		return err
	}
	job, err := d.managedCleanupJob()
	if err != nil {
		return err
	}
	var private bool
	if job != nil {
		defer job.Close()
		if err = mkdirCleanContents(job, managedOfferFile); err != nil {
			return err
		}
		private, err = d.privateManagedOffer(job)
		if err != nil {
			return err
		}
	}
	if m.Phase == "offering" {
		// With an existing queue inode, an empty queue on recovery is
		// ambiguous after the write was armed. A missing private offer
		// after an armed no-replace rename is also ambiguous.
		if m.OfferObject != (mkdirObject{}) && !private {
			return errTarget
		}
		j.rec.Phase = "revoking_offer"
		if err = j.save(); err != nil {
			return err
		}
	}
	if private {
		if ok, err := d.privateManagedOffer(job); err != nil || !ok {
			return errors.Join(errTarget, err)
		}
		if err = job.Remove(managedOfferFile); err != nil {
			return err
		}
	}
	if job != nil {
		if err = mkdirSyncDir(job); err != nil {
			return err
		}
		if err = mkdirCleanContents(job); err != nil {
			return err
		}
	}
	if err = d.publicQueueClear(ctx); err != nil {
		return err
	}
	// The ordinary early-retirement path now verifies the stage, clone,
	// placeholder and optional empty marked spoolJob. It never reoffers.
	j.rec.Phase = "arming"
	return j.save()
}
