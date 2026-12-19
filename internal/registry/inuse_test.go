package registry_test

import (
	"os"
	"path/filepath"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/registry"
)

var _ = Describe("InUse", func() {
	var dir string

	BeforeEach(func() { dir = filepath.Join(GinkgoT().TempDir(), "state") })

	It("is true while a store holds the directory, and false once it is closed", func() {
		store, _, err := registry.Open(dir)
		Expect(err).NotTo(HaveOccurred())

		Expect(registry.InUse(dir)).To(BeTrue())
		Expect(store.Close()).To(Succeed())
		Expect(registry.InUse(dir)).To(BeFalse())
	})

	It("leaves the holder's lock alone, so a second store is still refused", func() {
		store, _, err := registry.Open(dir)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(store.Close)

		Expect(registry.InUse(dir)).To(BeTrue())

		Expect(registry.Open(dir)).Error().To(MatchError(registry.ErrInUse))
	})

	It("does not hold the directory after it answers, so a store opens it", func() {
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		store, _, err := registry.Open(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(store.Close()).To(Succeed())

		Expect(registry.InUse(dir)).To(BeFalse())

		store, _, err = registry.Open(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(store.Close()).To(Succeed())
	})

	Context("with a probe running in a loop beside", func() {
		BeforeEach(func() {
			store, _, err := registry.Open(dir)
			Expect(err).NotTo(HaveOccurred())
			Expect(store.Close()).To(Succeed())
			stop, done := make(chan struct{}), make(chan struct{})
			var failed atomic.Int64
			go func() {
				defer close(done)
				for {
					select {
					case <-stop:
						return
					default:
						if _, err := registry.InUse(dir); err != nil {
							failed.Add(1)
						}
					}
				}
			}()
			DeferCleanup(func() {
				close(stop)
				<-done
				Expect(failed.Load()).To(BeZero(), "the probe failed")
			})
		})

		It("never refuses a store opening the directory", func() {
			for range 200 {
				store, _, err := registry.Open(dir)
				Expect(err).NotTo(HaveOccurred())
				Expect(store.Close()).To(Succeed())
			}
		})

		It("still refuses a second store while one holds the directory", func() {
			store, _, err := registry.Open(dir)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(store.Close)

			Expect(registry.Open(dir)).Error().To(MatchError(registry.ErrInUse))
		})
	})

	It("is false, and creates nothing, for a directory that does not exist or holds no lock file", func() {
		Expect(registry.InUse(dir)).To(BeFalse())
		Expect(dir).NotTo(BeAnExistingFile())

		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		Expect(registry.InUse(dir)).To(BeFalse())
		Expect(os.ReadDir(dir)).To(BeEmpty())
	})
})
